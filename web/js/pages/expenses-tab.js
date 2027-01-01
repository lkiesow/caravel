import { api } from "../api.js";
import { guardForm } from "../busy.js";
import { t, translatePage, getLocale } from "../i18n.js";
import { icon } from "../icon.js";
import { confirmDialog } from "../components/dialog.js";
import { renderMenu } from "../components/menu.js";
import { renderLoading } from "../components/loading.js";
import { getCurrentUser } from "../session.js";
import { byTitle } from "../sort.js";
import {
  formatMoney,
  parseMoney,
  moneyPlaceholder,
  moneyExample,
  currencyExponent,
  convertMinor,
  RATE_ONE,
} from "../format.js";

// A trip's expenses: the total, the rows grouped by the day they were spent,
// and one form that both adds and edits.
//
// No visibility grouping, unlike files and checklists — every expense on a trip
// is visible to everyone on it, deliberately, because hidden rows in a shared
// ledger make an incorrect total look correct. So there are no sections and no
// per-row permission questions: `readOnly` is one axis and comes from the trip
// role like every other tab's.
//
// `shared` is the other, and it decides whether *who paid* is a question worth
// asking. On a solo trip the answer is always you: the select would have one
// option, the payer line under every row would say the same name, and the
// per-person summary would be a table with one row in it. So all three appear
// only when somebody else is on the trip — the same reasoning file-list.js and
// checklist-list.js use for their visibility controls, applied to a different
// question.
//
// One form for both verbs rather than an inline editor per row. An expense is
// three fields that are edited together, so a row that expanded into a copy of
// the form would be a second copy of the same markup and the same validation;
// this way the form scrolls into view with the row it is editing highlighted.
//
// The total comes from the server (`total_minor`), not from summing the rows
// here. That keeps one implementation of the arithmetic, and it stays right
// even if this ever shows part of a longer list.
export async function renderExpensesTab(container, trip, { readOnly = false, shared = false } = {}) {
  renderLoading(container);

  let data = await api.get(`/trips/${trip.id}/expenses`);
  // Everyone who could have paid. Fetched only when it is going to be offered:
  // on a solo trip this is a request whose answer is a list of one, and the
  // endpoint needs only viewer so a read-only member can still load it to
  // render the names beside the rows.
  let members = [];
  if (shared) {
    try {
      members = await api.get(`/trips/${trip.id}/members`);
    } catch {
      // A failed member list must not take the ledger down with it: the amounts
      // are the point, and the payer select falls back to "just me" below.
      members = [];
    }
  }
  // The trip's locations, for the optional "what was this for" select. Loaded
  // in a try/catch and degrading to no select rather than taking the ledger
  // down: the amounts are the point of this tab, and a link to a location is a
  // convenience on top of them. Read-only callers skip the request entirely --
  // they get no form to put a select in, and the rows carry the location's
  // title from the server.
  let locations = [];
  if (!readOnly) {
    try {
      locations = await api.get(`/trips/${trip.id}/locations`);
      // Alphabetically, not in the trip's own location order: this select is
      // for finding one known place by name, and the manual/creation order the
      // API returns reads as random when you are scanning for a title. Same
      // collator settings as the locations tab, so umlauts and "Hut 2" before
      // "Hut 10" behave the way they do there.
      locations.sort(byTitle());
    } catch {
      locations = [];
    }
  }
  // The expense being edited, or null when the form is an add form.
  let editing = null;
  // Kept across re-renders so a failed save can say why without the message
  // being wiped by the render it triggers.
  let error = null;

  const currency = () => data.currency || trip.currency || "EUR";

  // Which currency the form is currently in. Held here rather than read off the
  // select, because the select does not exist on a single-currency trip and the
  // amount's exponent depends on this either way. Reset to the trip's own
  // whenever the form stops pointing at a particular expense -- opening an
  // editor, cancelling one, and saving.
  let formCurrency = currency();

  // The trip's *additional* currencies, from the trip rather than the ledger:
  // the expenses endpoint reports what each row was paid in, but the set on
  // offer is a property of the trip. Empty is the common case, and it is what
  // decides whether the form asks the question at all -- a trip with one
  // currency must look exactly as it did before Stage 32.
  const extraCurrencies = () => trip.currencies ?? [];
  const rateFor = (code) =>
    code === currency() ? RATE_ONE : (extraCurrencies().find((c) => c.code === code)?.rate_ppb ?? null);

  // What one row was paid in. The server always populates this, so the
  // empty-means-the-trip rule is never re-implemented here -- the fallback is
  // for a response predating the field, not a rule.
  const rowCurrency = (expense) => expense.currency || currency();

  function render() {
    container.innerHTML = `
      <div class="expenses">
        <!-- Total at the top because it is the headline number; who paid, the
             nets and the transfers all sit below the rows and the form, because
             they are conclusions drawn from them. Reading a balance before
             seeing what it is made of is what made the subset case
             inexplicable. -->
        <div class="expenses__summary">
          <span class="expenses__total-label" data-i18n="expenses.total"></span>
          <span class="expenses__total"></span>
        </div>
        <div class="expenses__days"></div>
        <p class="expenses__empty" data-i18n="expenses.empty" hidden></p>
        ${readOnly ? "" : `<div class="editor-card expenses__form-card"></div>`}
        ${
          shared
            ? `<div class="editor-card expenses__summary-card">
          <h2 data-i18n="expenses.summaryHeading"></h2>
          <div class="expenses__payers"></div>
          <div class="expenses__balances"></div>
        </div>`
            : ""
        }
      </div>
    `;
    translatePage(container);

    container.querySelector(".expenses__total").textContent = formatMoney(data.total_minor, currency());
    container.querySelector(".expenses__empty").hidden = data.expenses.length > 0;
    if (shared) {
      const payers = container.querySelector(".expenses__payers");
      const balances = container.querySelector(".expenses__balances");
      renderPayers(payers);
      renderBalances(balances);
      // A card with nothing but its heading in it is worse than no card, and
      // both sections decline to render on a trip with no expenses yet. Asked
      // after the fact rather than predicted, so the two rules for "is there
      // anything to say" stay inside the functions that own them.
      container.querySelector(".expenses__summary-card").hidden = !payers.children.length && !balances.children.length;
    }
    renderDays(container.querySelector(".expenses__days"));
    if (!readOnly) renderForm(container.querySelector(".expenses__form-card"));
  }

  // Who paid, and how much of the total each of them covered. The rows come
  // from the server already grouped and ordered (see payerTotals in
  // internal/httpapi/expenses.go), so nothing here decides what anybody paid.
  //
  // Not shown at all until there is something to show: a trip whose only
  // expenses are unattributed would otherwise render a one-row table restating
  // the total.
  function renderPayers(parent) {
    parent.replaceChildren();
    const rows = data.payers || [];
    if (!rows.length || (rows.length === 1 && !rows[0].user_id)) return;

    const heading = document.createElement("p");
    heading.className = "expenses__payers-heading";
    heading.textContent = t("expenses.whoPaid");
    parent.appendChild(heading);

    const list = document.createElement("ul");
    list.className = "expenses__payers-list";
    for (const row of rows) {
      const li = document.createElement("li");
      li.className = "expenses__payer";
      const name = document.createElement("span");
      name.className = "expenses__payer-name";
      name.textContent = payerLabel(row);
      if (!row.user_id) name.classList.add("expenses__payer-name--none");
      const paid = document.createElement("span");
      paid.className = "expenses__payer-paid";
      paid.textContent = formatMoney(row.paid_minor, currency());
      li.append(name, paid);
      list.appendChild(li);
    }
    parent.appendChild(list);
  }

  // What to call a payer. A null id is an expense nobody is recorded as having
  // paid for -- an account that has since been deleted, or somebody outside the
  // trip -- and it gets a plain label rather than a blank, because an empty
  // name reads as a rendering bug rather than as a fact about the row.
  function payerLabel(row) {
    if (!row.user_id) return t("expenses.payer.none");
    return row.display_name || t("expenses.payer.none");
  }

  // Who owes whom. Every number here comes from the server (see
  // computeBalances in internal/httpapi/expense_balances.go) -- recomputing a
  // balance in the client would be a second implementation of the rounding rule
  // in splitAmount, and the two would eventually disagree about what somebody
  // owes depending on which screen they were looking at.
  //
  // Two sections: where everyone stands, and what would settle it. The second
  // is advice, not a record: nothing here marks a debt as paid, which is why
  // the heading says "to settle up" rather than anything more official.
  function renderBalances(parent) {
    parent.replaceChildren();
    const balances = data.balances;
    if (!balances) return;

    // A trip where nobody owes anybody renders the heading and the "settled"
    // line, not an empty box: "you are square" is worth saying.
    const unsettled = (balances.people || []).some((p) => p.net_minor !== 0);
    if (!unsettled && !balances.unattributed_minor) {
      if (!data.expenses.length) return;
      const settled = document.createElement("p");
      settled.className = "expenses__balances-settled";
      settled.textContent = t("expenses.balances.settled");
      parent.append(headingEl(t("expenses.balances.heading")), settled);
      return;
    }

    parent.appendChild(headingEl(t("expenses.balances.heading")));

    const list = document.createElement("ul");
    list.className = "expenses__balance-list";
    for (const person of balances.people || []) {
      const li = document.createElement("li");
      li.className = "expenses__balance";
      const name = document.createElement("span");
      name.className = "expenses__balance-name";
      name.textContent = person.display_name || t("expenses.payer.none");
      const value = document.createElement("span");
      value.className = "expenses__balance-net";
      // Rendered as a direction plus a positive amount rather than a signed
      // number: "owes 12.50" is read correctly first time, where "-12.50"
      // needs the reader to work out whose sign convention it is.
      if (person.net_minor > 0) {
        value.textContent = t("expenses.balances.isOwed", { amount: formatMoney(person.net_minor, currency()) });
        value.classList.add("expenses__balance-net--credit");
      } else if (person.net_minor < 0) {
        value.textContent = t("expenses.balances.owes", { amount: formatMoney(-person.net_minor, currency()) });
        value.classList.add("expenses__balance-net--debt");
      } else {
        value.textContent = t("expenses.balances.even");
        value.classList.add("expenses__balance-net--even");
      }
      li.append(name, value);
      list.appendChild(li);
    }
    parent.appendChild(list);

    if ((balances.transfers || []).length) {
      parent.appendChild(headingEl(t("expenses.balances.settleHeading")));
      const transfers = document.createElement("ul");
      transfers.className = "expenses__transfer-list";
      for (const transfer of balances.transfers) {
        const li = document.createElement("li");
        li.className = "expenses__transfer";
        // Split into who-pays-whom and how-much, so the amount lands in the
        // same right-hand column as every other amount on the tab rather than
        // trailing off the end of a sentence. The copy therefore holds no
        // {amount}: see expenses.balances.transfer.
        const who = document.createElement("span");
        who.className = "expenses__transfer-who";
        who.textContent = t("expenses.balances.transfer", {
          from: transfer.from_display_name || t("expenses.payer.none"),
          to: transfer.to_display_name || t("expenses.payer.none"),
        });
        const amount = document.createElement("span");
        amount.className = "expenses__transfer-amount";
        amount.textContent = formatMoney(transfer.amount_minor, currency());
        li.append(who, amount);
        transfers.appendChild(li);
      }
      parent.appendChild(transfers);
    }

    // Said out loud rather than folded into the numbers above: an expense
    // nobody is recorded as paying cannot be attributed, so it is left out of
    // the balance entirely. Splitting it would be a confidently wrong number.
    if (balances.unattributed_minor) {
      const note = document.createElement("p");
      note.className = "expenses__balances-note";
      note.textContent = t("expenses.balances.unattributed", {
        amount: formatMoney(balances.unattributed_minor, currency()),
      });
      parent.appendChild(note);
    }
  }

  function headingEl(text) {
    const heading = document.createElement("p");
    heading.className = "expenses__payers-heading";
    heading.textContent = text;
    return heading;
  }

  function isEveryone(ids) {
    return ids.length === members.length && members.every((m) => ids.includes(m.user_id));
  }

  // The people an expense was shared with, as a readable list -- or null when
  // it was shared with the whole trip, which needs no explaining.
  //
  // Intl.ListFormat rather than joining with commas: "Anna, Ben and you" needs
  // a conjunction that differs per language, and the browser already knows it.
  //
  // Given getLocale() explicitly, unlike the money and date formatters in
  // format.js, which take the browser's locale. The distinction is real: a
  // thousands separator is a preference about how *you* like numbers, but the
  // word "and" is part of a translated sentence. Left on the browser locale
  // this produced "Nur für Other User and dich" -- an English conjunction
  // inside German copy.
  function subsetShareNames(expense) {
    const ids = expense.share_user_ids || [];
    if (!members.length || isEveryone(ids)) return null;

    const names = [];
    let unknown = 0;
    for (const id of ids) {
      const member = members.find((m) => m.user_id === id);
      if (data.former_sharers?.[id]) names.push(data.former_sharers[id]);
      else if (!member) unknown++;
      else names.push(member.is_self ? t("expenses.shares.you") : member.display_name);
    }
    // Somebody in the share set who has since left the trip is not in the
    // member list. Naming only the people we can name would understate the
    // split, which is the exact confusion this line exists to remove, so their
    // presence is stated instead of dropped.
    if (unknown > 0) names.push(t("expenses.shares.former"));
    if (!names.length) return null;

    try {
      return new Intl.ListFormat(getLocale(), { style: "long", type: "conjunction" }).format(names);
    } catch {
      return names.join(", ");
    }
  }

  // What the reading user owes for one expense. `share_minor` is null when they
  // are not among the people it was for, which is a different statement from a
  // share of zero and reads differently.
  function shareLabel(expense) {
    if (expense.share_minor === null || expense.share_minor === undefined) return t("expenses.notShared");
    return t("expenses.yourShare", { amount: formatMoney(expense.share_minor, currency()) });
  }

  // Grouped by spent_on, in the order the server sent (newest day first), so
  // the grouping never disagrees with the sort.
  function renderDays(parent) {
    const days = [];
    for (const expense of data.expenses) {
      const last = days[days.length - 1];
      if (last && last.date === expense.spent_on) last.expenses.push(expense);
      else days.push({ date: expense.spent_on, expenses: [expense] });
    }

    for (const day of days) {
      const section = document.createElement("div");
      section.className = "expenses__day";
      const heading = document.createElement("p");
      heading.className = "expenses__day-heading";
      heading.textContent = formatDay(day.date);
      section.appendChild(heading);
      const list = document.createElement("ul");
      list.className = "expenses__list";
      for (const expense of day.expenses) renderRow(list, expense);
      section.appendChild(list);
      parent.appendChild(section);
    }
  }

  // The day heading, in the browser's locale like every other date in the app
  // (see format.js). Weekday included because "which day was that" is the
  // question you actually have when reading a trip's spending back.
  function formatDay(date) {
    const parsed = new Date(`${date}T00:00:00`);
    return new Intl.DateTimeFormat(undefined, { weekday: "short", month: "short", day: "numeric" }).format(parsed);
  }

  function renderRow(list, expense) {
    const li = document.createElement("li");
    li.className = "expenses__row";
    li.dataset.expenseId = expense.id;
    if (editing && editing.id === expense.id) li.classList.add("expenses__row--editing");
    li.innerHTML = `
      <span class="expenses__row-main">
        <span class="expenses__row-title"></span>
        <span class="expenses__row-location" hidden></span>
        ${shared ? `<span class="expenses__row-payer"></span>` : ""}
        ${shared ? `<span class="expenses__row-share"></span>` : ""}
        ${shared ? `<span class="expenses__row-shares"></span>` : ""}
      </span>
      <span class="expenses__row-amount"></span>
      <span class="expenses__row-actions"></span>
    `;
    // Assigned as text rather than interpolated, so a title containing markup
    // is a title containing markup.
    li.querySelector(".expenses__row-title").textContent = expense.title;
    // Original first, converted after: what was handed over is the fact, and
    // the converted figure is an approximation of it -- which is why it is
    // muted, smaller, and prefixed with a tilde. A row in the trip's own
    // currency renders exactly as it always did, with no second figure at all.
    const amountEl = li.querySelector(".expenses__row-amount");
    amountEl.textContent = formatMoney(expense.amount_minor, rowCurrency(expense));
    if (rowCurrency(expense) !== currency()) {
      const converted = document.createElement("span");
      converted.className = "expenses__row-converted";
      converted.textContent = t("expenses.converted", {
        amount: formatMoney(expense.converted_minor, currency()),
      });
      amountEl.appendChild(converted);
    }
    // A second line under the title rather than a fourth column: at 324px the
    // row already gives the amount and the menu fixed width, and a name is the
    // piece that would have had to truncate to nothing.
    //
    // It carries who paid and what the reader themselves owes, which is the one
    // number a person reading a shared ledger is actually looking for. The
    // whole split is not spelled out per row -- that is what the balances are
    // for.
    const payerEl = li.querySelector(".expenses__row-payer");
    if (payerEl) {
      payerEl.textContent = t("expenses.paidBy", {
        name: payerLabel({ user_id: expense.payer_user_id, display_name: expense.payer_display_name }),
      });
    }
    // The location this was for, when it names one -- most expenses do not, and
    // the line stays hidden for those. A real <a href> with data-link rather
    // than a click handler: the router intercepts those, so navigation stays
    // client-side while middle-click, open-in-new-tab and "copy link address"
    // keep working. Same reasoning itinerary-tab.js gives for its entry link.
    //
    // This is the whole point of the link: reading "Ferry, 45.00" a month later
    // and wanting to know which ferry, the answer is one tap away, where the
    // picture and the notes are.
    const locationEl = li.querySelector(".expenses__row-location");
    if (expense.location_id && expense.location_title) {
      const link = document.createElement("a");
      link.href = `/trips/${trip.id}/locations/${expense.location_id}`;
      link.dataset.link = "";
      link.className = "expenses__row-location-link";
      link.textContent = expense.location_title;
      locationEl.appendChild(link);
      locationEl.hidden = false;
    }

    // On its own line rather than joined to the payer with a "·". Together they
    // ran to about 38 characters, which does not fit the row at 324px -- and
    // the half that got truncated was the amount, the one number on the line
    // somebody is actually looking for.
    const shareEl = li.querySelector(".expenses__row-share");
    if (shareEl) shareEl.textContent = shareLabel(expense);

    // Who the expense was for, but only when that is not everybody. This is the
    // line the balances were missing: with three people on a trip and an
    // expense shared by two of them, the rows gave no way to see where the
    // final numbers came from. An expense split with the whole trip says
    // nothing here, which keeps the common case as quiet as it was.
    const sharesEl = li.querySelector(".expenses__row-shares");
    if (sharesEl) {
      const names = subsetShareNames(expense);
      if (names) sharesEl.textContent = t("expenses.onlyFor", { people: names });
      else sharesEl.hidden = true;
    }

    if (!readOnly) {
      renderMenu(li.querySelector(".expenses__row-actions"), {
        iconName: "ellipsis-vertical",
        chevron: false,
        triggerClass: "expenses__row-trigger",
        // Empty rather than omitted: everything here is an action, so the
        // trigger stays silent. Same reasoning as the checklist row's menu.
        label: "",
        ariaLabel: "expenses.rowActions",
        items: [
          { value: "edit", label: t("expenses.edit"), iconName: "pencil", action: true },
          { value: "delete", label: t("common.delete"), iconName: "trash-2", action: true, danger: true },
        ],
        onSelect: async (action) => {
          if (action === "edit") {
            editing = expense;
            // The form opens in the currency the expense was paid in, so the
            // amount it prefills is the amount that was typed.
            formCurrency = rowCurrency(expense);
            error = null;
            render();
            const card = container.querySelector(".expenses__form-card");
            card?.scrollIntoView({ block: "nearest" });
            card?.querySelector('[name="title"]')?.focus();
            return;
          }
          if (!(await confirmDialog({ messageKey: "expenses.deleteConfirm" }))) return;
          await api.delete(`/expenses/${expense.id}`);
          await reload();
        },
      });
    }
    list.appendChild(li);
  }

  function renderForm(card) {
    const isEditing = editing !== null;
    // Keep the two lists separate. A former payer need not have shared the expense.
    const payers = [...members];
    const sharers = [...members];
    const editingIDs = editing?.share_user_ids || [];
    if (editing?.payer_user_id && !members.some((m) => m.user_id === editing.payer_user_id)) {
      payers.push({
        user_id: editing.payer_user_id,
        display_name: editing.payer_display_name || t("expenses.shares.former"),
      });
    }
    for (const id of editingIDs) {
      if (!members.some((m) => m.user_id === id)) {
        sharers.push({ user_id: id, display_name: data.former_sharers?.[id] || t("expenses.shares.former") });
      }
    }
    card.innerHTML = `
      <h2 data-i18n="${isEditing ? "expenses.editHeading" : "expenses.addHeading"}"></h2>
      <form class="entry-form expenses__form" novalidate>
        <p class="entry-form__error" role="alert" hidden></p>
        <label>
          <span data-i18n="expenses.form.title"></span>
          <input type="text" name="title" required />
        </label>
        <label>
          <span class="expenses__amount-label"></span>
          <!-- text with inputmode rather than type="number": the parsing is
               exact and separator-tolerant in format.js, and a numeric keypad
               is what inputmode is for. -->
          <div class="expenses__amount-row">
            <input type="text" name="amount" inputmode="decimal" required />
            ${
              // Absent entirely on a single-currency trip, which is the common
              // case: a select with one option is a question with one answer.
              extraCurrencies().length
                ? `<select name="currency" class="expenses__currency">
                     ${[currency(), ...extraCurrencies().map((c) => c.code)]
                       .map((code) => `<option value="${code}"${code === formCurrency ? " selected" : ""}>${code}</option>`)
                       .join("")}
                   </select>`
                : ""
            }
          </div>
        </label>
        <p class="expenses__converted-preview" hidden></p>
        <label>
          <span data-i18n="expenses.form.date"></span>
          <input type="date" name="spentOn" required />
        </label>
        ${
          locations.length
            ? `<label>
          <span data-i18n="expenses.form.location"></span>
          <!-- Optional, and empty by default: most expenses are not about one
               place, and a select that insisted would mean inventing a
               location for the groceries. -->
          <select name="locationId">
            <option value="" data-i18n="expenses.form.locationNone"></option>
            ${locations.map((i) => `<option value="${i.id}"></option>`).join("")}
          </select>
        </label>`
            : ""
        }
        ${
          shared && members.length
            ? `<label>
          <span data-i18n="expenses.form.payer"></span>
          <select name="payer">
            ${payers.map((m) => `<option value="${m.user_id}"></option>`).join("")}
            <option value=""></option>
          </select>
        </label>
        <div class="expenses__shares">
          <!-- Everything-splits-evenly is the overwhelmingly common case, so it
               is one checkbox and the member list only appears when somebody
               actually wants a subset. The form used to show every member's
               checkbox on every expense, which was a row of controls to read
               past for a decision almost nobody was making. -->
          <label class="expenses__share-choice expenses__share-all">
            <input type="checkbox" name="shareAll" checked />
            <span data-i18n="expenses.form.shareAll"></span>
          </label>
          <span id="expense-shares-label" data-i18n="expenses.form.shares" hidden></span>
          <div class="expenses__shares-group" role="group" aria-labelledby="expense-shares-label" hidden>
            ${sharers
              .map(
                (m) => `<label class="expenses__share-choice">
              <input type="checkbox" name="share" value="${m.user_id}" />
              <span></span>
            </label>`
              )
              .join("")}
          </div>
        </div>`
            : ""
        }
        <div class="btn-row">
          <button type="submit" class="btn btn-primary">${icon("check")} <span data-i18n="${isEditing ? "common.save" : "expenses.add"}"></span></button>
          ${isEditing ? `<button type="button" class="btn btn-secondary" data-action="cancel">${icon("x")} <span data-i18n="common.cancel"></span></button>` : ""}
        </div>
      </form>
    `;
    translatePage(card);

    const form = card.querySelector("form");
    const errorEl = card.querySelector(".entry-form__error");
    const previewEl = card.querySelector(".expenses__converted-preview");

    // The label, the placeholder and the example all name the *selected*
    // currency rather than the trip's, so switching the select re-answers
    // "what unit does this field want" everywhere it was asked -- including
    // the exponent, which is why a JPY row stops offering decimals.
    function syncCurrency() {
      card.querySelector(".expenses__amount-label").textContent = t("expenses.form.amount", {
        currency: formCurrency,
      });
      form.elements.amount.placeholder = moneyPlaceholder(formCurrency);
      syncPreview();
    }

    // The converted figure, live under the field. The server remains the
    // authority -- every stored total comes back converted from it -- and this
    // exists only so the number the user most wants confirmed does not need a
    // round trip. Silent when the amount is unparseable: a preview is not the
    // place to report a typo, the submit is.
    function syncPreview() {
      const rate = rateFor(formCurrency);
      const minor = parseMoney(form.elements.amount.value, formCurrency);
      if (formCurrency === currency() || rate === null || minor === null) {
        previewEl.hidden = true;
        return;
      }
      previewEl.textContent = t("expenses.converted", {
        amount: formatMoney(convertMinor(minor, rate), currency()),
      });
      previewEl.hidden = false;
    }

    if (form.elements.currency) {
      form.elements.currency.addEventListener("change", (e) => {
        formCurrency = e.target.value;
        syncCurrency();
      });
    }
    form.elements.amount.addEventListener("input", syncPreview);
    syncCurrency();

    // Option labels as text, not interpolated markup: a display name is
    // whatever somebody typed into their profile.
    if (form.elements.payer) {
      const options = [...form.elements.payer.options];
      payers.forEach((m, i) => {
        options[i].textContent = m.is_self ? t("expenses.payer.me", { name: m.display_name }) : m.display_name;
      });
      // The last option is the deliberate "nobody": an expense somebody outside
      // the trip paid for. Absent from the list until now, because Milestone 3
      // could only produce it by omitting the field.
      options[options.length - 1].textContent = t("expenses.payer.none");
    }

    // Location options, named the same way and for the same reason: a location
    // title is whatever somebody typed.
    if (form.elements.locationId) {
      const options = [...form.elements.locationId.options];
      locations.forEach((location, i) => {
        options[i + 1].textContent = location.title;
      });
    }

    // Share checkboxes, labelled the same way as the payer options.
    const shareBoxes = [...card.querySelectorAll('[name="share"]')];
    shareBoxes.forEach((box, i) => {
      const m = sharers[i];
      box.nextElementSibling.textContent = m.is_self ? t("expenses.payer.me", { name: m.display_name }) : m.display_name;
    });

    const shareAll = form.elements.shareAll;
    const shareGroup = card.querySelector(".expenses__shares-group");
    const shareGroupLabel = card.querySelector("#expense-shares-label");
    function syncShareGroup() {
      const choosing = shareAll && !shareAll.checked;
      if (shareGroup) shareGroup.hidden = !choosing;
      if (shareGroupLabel) shareGroupLabel.hidden = !choosing;
      // Opening the picker starts from everyone rather than from nothing: it is
      // a list to narrow, not one to build from scratch.
      if (choosing && !shareBoxes.some((b) => b.checked)) {
        for (const box of shareBoxes) box.checked = true;
      }
    }
    shareAll?.addEventListener("change", syncShareGroup);

    if (isEditing) {
      form.elements.title.value = editing.title;
      form.elements.amount.value = majorUnits(editing.amount_minor, formCurrency);
      // The preview was synced above against an empty field, so a foreign-
      // currency expense would open showing no converted figure until the
      // amount was touched -- which is the one moment it is most worth seeing.
      syncPreview();
      form.elements.spentOn.value = editing.spent_on;
      if (form.elements.payer) form.elements.payer.value = editing.payer_user_id || "";
      // The server sends the *effective* set, so an expense that was never
      // pinned arrives listing everybody -- which is exactly what it means, and
      // the toggle stays on "everyone". A genuine subset opens the picker with
      // its own people ticked.
      for (const box of shareBoxes) box.checked = editingIDs.includes(box.value);
      if (shareAll) shareAll.checked = isEveryone(editingIDs);
      // A location deleted since is no longer in the select, and the value
      // falls through to "none" -- which is what the server holds for it too,
      // the column being ON DELETE SET NULL.
      if (form.elements.locationId) form.elements.locationId.value = editing.location_id || "";
    } else {
      // A new expense defaults to today, clamped into the trip's own dates when
      // it has them: entering yesterday's dinner is a correction, entering one
      // outside the trip entirely is usually a typo.
      form.elements.spentOn.value = defaultDate();
      // Defaults to you, which is what the server deliberately does not do.
      if (form.elements.payer) form.elements.payer.value = getCurrentUser()?.id || "";
      // A new expense is for everyone by default: splitting the whole trip is
      // the common case, and narrowing it is the deliberate act.
      for (const box of shareBoxes) box.checked = true;
      if (shareAll) shareAll.checked = true;
    }
    syncShareGroup();
    if (error) {
      errorEl.textContent = error;
      errorEl.hidden = false;
    }

    card.querySelector('[data-action="cancel"]')?.addEventListener("click", () => {
      editing = null;
      // Back to an add form, which starts in the trip's own currency however
      // the abandoned edit was denominated.
      formCurrency = currency();
      error = null;
      render();
    });

    guardForm(form, async () => {
      const title = form.elements.title.value.trim();
      const amountMinor = parseMoney(form.elements.amount.value, formCurrency);
      const spentOn = form.elements.spentOn.value;

      // Reported here rather than sent to be refused: the server checks all
      // three too, but a message beside the field beats one that arrives as a
      // failed request. The amount is the one that needs local parsing anyway.
      if (!title) return fail(t("expenses.error.title"));
      if (amountMinor === null) return fail(t("expenses.error.amount", { example: moneyExample(formCurrency) }));
      if (!spentOn) return fail(t("expenses.error.date"));
      // Unticking everybody has no meaning -- an expense for nobody cannot be
      // split -- and the server would read an empty set as "everyone", so it
      // is refused here rather than silently doing the opposite. Only asked
      // when the picker is open; the toggle cannot express "nobody".
      if (shareAll && !shareAll.checked && !shareBoxes.some((b) => b.checked)) {
        return fail(t("expenses.error.shares"));
      }

      const body = {
        title,
        amount_minor: amountMinor,
        // Always sent, even when it is the trip's own: the server accepts the
        // main currency named explicitly and normalises it away, so there is no
        // reason for this client to have two shapes of request.
        currency: formCurrency,
        spent_on: spentOn,
        // Always sent explicitly: the server deliberately has no default (see
        // internal/httpapi/expenses.go), so "who paid" is this client's
        // decision. On a shared trip it is the select's value, empty meaning
        // nobody; on a solo trip there is no control and it is always you, and
        // when editing there it is the payer the expense already had rather
        // than whoever opened the form.
        payer_user_id: payerFromForm(form),
        share_user_ids: sharesFromForm(),
        // Empty means "no location", and is sent rather than omitted: the
        // server reads an absent location_id as none, so on a PATCH that clears an
        // existing link either way -- sending it explicitly says so out loud.
        location_id: form.elements.locationId?.value || null,
      };

      try {
        if (isEditing) await api.patch(`/expenses/${editing.id}`, body);
        else await api.post(`/trips/${trip.id}/expenses`, body);
      } catch (err) {
        return fail(err?.body?.error || t("common.error"));
      }
      editing = null;
      formCurrency = currency();
      error = null;
      await reload();
    });

    // Everybody ticked is sent as an empty list, not as the full list. Both
    // mean "everyone" today, but only the empty one *keeps* meaning it when
    // somebody joins the trip -- so an unrelated edit does not quietly pin an
    // expense that was never pinned.
    function sharesFromForm() {
      if (!shareAll) {
        // A solo trip can still have a former sharer. If the member lookup
        // failed, the trip count (which excludes the owner) still tells us
        // when the expense was for a subset.
        const hasFormer = editingIDs.some((id) => data.former_sharers?.[id] !== undefined);
        return hasFormer || editingIDs.length < trip.member_count + 1 ? editingIDs : [];
      }
      if (shareAll.checked) return [];
      const ids = shareBoxes.filter((b) => b.checked).map((b) => b.value);
      return isEveryone(ids) ? [] : ids;
    }

    function payerFromForm(form) {
      if (form.elements.payer) return form.elements.payer.value || null;
      if (isEditing) return editing.payer_user_id;
      return getCurrentUser()?.id || null;
    }

    function fail(message) {
      error = message;
      errorEl.textContent = message;
      errorEl.hidden = false;
    }
  }

  // Shown in the amount field when editing: minor units back to the plain
  // decimal a person types, with no currency symbol or grouping in the way.
  // The currency is a parameter rather than the trip's: an expense being edited
  // is typed back in the currency it was paid in, and yen have no decimals to
  // put back.
  function majorUnits(amountMinor, code) {
    const exponent = currencyExponent(code);
    if (exponent <= 0) return String(amountMinor);
    return (amountMinor / 10 ** exponent).toFixed(exponent);
  }

  function defaultDate() {
    const today = new Date().toISOString().slice(0, 10);
    if (trip.start_date && today < trip.start_date) return trip.start_date;
    if (trip.end_date && today > trip.end_date) return trip.end_date;
    return today;
  }

  // Re-fetched rather than patched in place: the total is the server's answer,
  // so a local edit would have to recompute it here to stay consistent -- which
  // is the second implementation of the arithmetic this tab exists to avoid.
  //
  // The members come along, because the share sets in the answer name everyone
  // on the trip *now*. Held against an older member list, somebody who has just
  // joined would be shown as having left. If only the members fail to load, the
  // list we have is still the best one.
  async function reload() {
    [data, members] = await Promise.all([
      api.get(`/trips/${trip.id}/expenses`),
      shared ? api.get(`/trips/${trip.id}/members`).catch(() => members) : members,
    ]);
    render();
  }

  render();
}
