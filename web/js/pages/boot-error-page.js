import { translatePage } from "../i18n.js";

// Shown when the app could not start for any reason other than "not logged
// in": the server is down, the connection is gone, or rendering threw. The
// session may well still be valid, so this must not look like a logout - see
// boot() in app.js.
//
// It replaces the whole app, header included, because without a user there is
// no header to draw. No link home either: every route needs the request that
// just failed, so trying again is the only thing left to do.
export function renderBootErrorPage(container, { onRetry }) {
  container.innerHTML = `
    <main class="boot-error">
      <div role="alert">
        <h1 data-i18n="bootError.title"></h1>
        <p data-i18n="bootError.body"></p>
      </div>
      <button type="button" class="btn btn-primary" data-i18n="bootError.retry"></button>
    </main>
  `;
  translatePage(container);
  container.querySelector("button").addEventListener("click", onRetry);
}
