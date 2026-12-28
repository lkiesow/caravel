# Server and database

All configuration is environment variables. Every one has a working default, so
a bare `docker compose up -d` is a complete installation — this page is what to
change when the defaults do not fit.

## The variables

| Variable | Default | Purpose |
|---|---|---|
| `CARAVEL_PORT` | `8080` | HTTP listen port |
| `CARAVEL_DB_DRIVER` | `sqlite` | `sqlite` or `postgres`. Anything else is refused at startup |
| `CARAVEL_DB_DSN` | `data/caravel.db` | SQLite file path, or a Postgres connection string |
| `CARAVEL_UPLOAD_DIR` | `uploads` | Where uploaded images and documents are stored |
| `CARAVEL_WEB_DIR` | *(unset)* | Serve the frontend live from this directory instead of the copy embedded in the binary — unbundled, unminified and uncached. A development setting — see `make dev` |
| `CARAVEL_GEOCODER_URL` | OpenStreetMap Nominatim | Address-search endpoint — see [Address search](address-search.md) |
| `CARAVEL_MAP_STYLE_URL` | the bundled Liberty style | The vector map style the browser draws — see [Map style](map-style.md) |
| `CARAVEL_MAP_STYLE_DARK_URL` | the bundled dark style | The same, for readers who chose a dark map |
| `CARAVEL_TRUSTED_PROXIES` | the private ranges | Networks whose `X-Forwarded-For` is believed when attributing a request to a client address. A comma-separated list of CIDR ranges and addresses; `none` to trust nothing. Replaces the default rather than extending it — see [Behind a reverse proxy](../running/reverse-proxy.md) |
| `CARAVEL_FETCH_ADDITIONAL_BLOCKED_NETWORKS` | *(unset)* | More networks the server must not fetch from on behalf of a user or a web page. A comma-separated list of CIDR ranges and addresses. Adds to the built-in list, which always applies — see [Blocked networks](#blocked-networks) |
| `CARAVEL_BASE_URL` | *(unset)* | The public origin the instance is reached under, scheme and host, no path — for example `https://caravel.example`. Used only to build the absolute URLs in the social preview tags. Unset derives it from each request, which is right behind an ordinary reverse proxy; set it if something in front rewrites `Host` |
| `CARAVEL_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` — see [Logging](#logging) |
| `CARAVEL_LOG_FORMAT` | `text` | `text` or `json` |
| `CARAVEL_METRICS_TOKEN` | *(unset)* | Turns on `GET /metrics` for Prometheus, and is the bearer token a scraper must send. At least 16 characters. Unset means no metrics — see [Metrics](#metrics) |

The container image sets `CARAVEL_DB_DSN=/data/caravel.db` and
`CARAVEL_UPLOAD_DIR=/uploads`, which is why the compose files mount volumes at
those two paths.

The assistant has its own variables, all unset by default, on [The
assistant](assistant.md).

The two map style variables have a page of their own, mostly to say that you
probably do not need them: the map is drawn in the browser, so its labels
already follow each reader's own language, which is what the old tile
variables existed to work around. What is left is choosing who serves your map
data — self-hosting, or a commercial provider. See [Map style](map-style.md).

## Where to put them

The repository ships `.env.sample`: every variable above and every one on the
assistant page, commented out at its default, with a line on what each does.
Copy it beside the compose file and uncomment what you want to change —

```sh
cp .env.sample .env
```

— because both compose files read `.env` if it exists. It is gitignored, which
is the point: `.env.sample` never holds a value, so the file with your API key
in it is not the file tracked in git.

An RPM installation has the same thing at `/etc/caravel/caravel.conf`, read by
the systemd unit as an `EnvironmentFile` and marked `noreplace` so an upgrade
does not overwrite it. A prebuilt binary under systemd wants an
`EnvironmentFile` of its own, in the same format.

## Blocked networks

Some features make the server request an address that a user or a web page
supplied: adding an image by URL, resolving a pasted Google Maps link, and the
assistant reading web pages. These requests only go to public addresses, so that
nobody can use them to reach your internal network. This is always refused:

- the machine itself (`127.0.0.0/8`, `::1`)
- private networks (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`)
- link-local addresses, which include cloud metadata services
  (`169.254.0.0/16`, `fe80::/10`)
- Tailscale and carrier-grade NAT (`100.64.0.0/10`)
- multicast, reserved and other special-purpose ranges

If machines on your network have public addresses but are not meant for everyone,
as is common at universities, Caravel cannot tell. Name those networks yourself:

```sh
CARAVEL_FETCH_ADDITIONAL_BLOCKED_NETWORKS=203.0.113.0/24,2001:db8::/32
```

This adds to the list above. No setting removes anything from it. An entry that
is not an address or a range stops the server at startup.

Services you configure yourself, such as the language model, the geocoder or the
search provider, are not affected and may be on an internal address.

## Logging

The server logs to standard error, one record per line, at `info` by default.
`docker logs caravel` or `journalctl -u caravel` is where to read it.

`CARAVEL_LOG_FORMAT=json` swaps the format for one a collector can parse.
Text is the default because the log of a self-hosted instance is usually read
by a person, and one line beats a wall of JSON when you are looking at it
directly.

### Debug is how the assistant explains itself

`CARAVEL_LOG_LEVEL=debug` is worth knowing about specifically because of the
[assistant](assistant.md). A run takes half a minute or more and, at any other
level, says nothing at all about where that time went. At `debug` it accounts
for itself:

```
level=DEBUG msg="assist: run started" run=1 mode=enrich model=... search=serper
level=DEBUG msg="assist: turn" run=1 turn=1 ms=2104 finish=tool_calls spent_tokens=1450 tool_calls=1
level=DEBUG msg="assist: tool call" run=1 name=web_search args="{\"query\":\"...\"}" ms=880 ok=true result_bytes=1523
level=DEBUG msg="assist: tool call" run=1 name=fetch_page args="{\"url\":\"...\"}" ms=1310 ok=true result_bytes=11702
level=DEBUG msg="assist: gathering finished" run=1 reason=answered turns=4 tool_calls=5 spent_tokens=48210 ms=21400
level=DEBUG msg="assist: composed" run=1 ms=18900 messages=14 tokens=13400 ok=true
level=DEBUG msg="assist: run finished" run=1 ms=41200 fields=4 links=2 sources=3
```

Every record carries a `run` number, so two people using it at once can be
told apart in a log that interleaves them. `reason` on the gathering line says
why the research stopped — `answered`, `deadline`, `budget`, `turn_ceiling` or
`tool_call_ceiling` — which is the difference between a model that finished and
one that ran out of something.

Two things deliberately never appear in it: the API key, and the text of a
fetched page. The page URL and the number of bytes extracted from it are
what a person debugging actually needs, and the body is up to 12 KB of somebody
else content per read.

This is verbose and it is emitted per run, so it is not a level to leave on for
an instance other people use. Nothing above `debug` is logged for an ordinary
run, though, so turning it on to answer a question and off again costs nothing.

A run that *fails* is logged at `error` whatever the level is set to, with the
provider's actual complaint — the browser only ever sees a fixed sentence, so
this is the only place the real cause is written down.

## Metrics

Setting `CARAVEL_METRICS_TOKEN` turns on `GET /metrics`, which serves
Prometheus metrics, in OpenMetrics format to any scraper that asks for it. It
is on the same port as the app, so whatever publishes the app publishes it too.
The token is all that protects it, which is why a short one stops the server.
Generate one:

```sh
openssl rand -hex 32
```

Without the token, `/metrics` answers 404. With the wrong one, it answers 401.
A Prometheus scrape job:

```yaml
scrape_configs:
  - job_name: caravel
    scheme: https
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/caravel-token
    static_configs:
      - targets: [caravel.example]
```

What it exports:

| Metric | What it is |
|---|---|
| `caravel_http_requests_total` | Requests by `method`, `route` and status `code`. `route` is the matched pattern (`/api/trips/{tripId}`), not the raw path; every static file is `static` |
| `caravel_http_request_duration_seconds` | Request duration histogram, by `method` and `route` |
| `caravel_blob_writes_total` | Files written to upload storage — uploads and the images resized from them — by `result` (`ok` or `error`) |
| `caravel_blob_write_bytes` | Size histogram of those files |
| `caravel_sessions_active` | Logged-in sessions that have not expired. Counted on each scrape |
| `caravel_users`, `caravel_trips`, `caravel_expenses` | How many of each the instance holds. Counted on each scrape |
| `caravel_locations` | Locations by `category` (`site`, `stay`, `transport`, `area`, `food`, `event`, `shop`). A category with no locations has no series |
| `caravel_files`, `caravel_files_size_bytes` | Uploaded documents: how many, and their total size |
| `caravel_build_info` | Always 1; the `version` label is the running build |
| `go_sql_*{db_name="caravel"}` | The database connection pool: open, in use, idle, waits |
| `go_*`, `process_*` | The Go runtime and the process: memory, goroutines, CPU, open files |

## Bad values stop the server

A typo in a configuration value fails at startup with the variable named, rather
than falling back to a default nobody asked for. `CARAVEL_DB_DRIVER=postgress`
does not start; neither does a malformed number or duration. This is deliberate:
silently ignoring `CARAVEL_ASSIST_MAX_TOKENS=12O000` — with a letter O — is how
somebody spends a week wondering why their change did nothing.

## SQLite

The default, and nothing to install. The file is created and migrated on
startup. Suitable well past the size a household reaches: it is a single
process, and reads do not block each other.

## Postgres

For an existing Postgres you would rather keep everything in:

```sh
CARAVEL_DB_DRIVER=postgres
CARAVEL_DB_DSN=postgres://caravel:password@localhost:5432/caravel?sslmode=disable
```

Migrations run automatically on startup for both dialects — there is no separate
migrate step.

!!! warning "Choose once"

    Nothing moves data between the two dialects. Caravel will happily create its
    schema in either, but switching later means starting empty.

## Uploads are always local disk

Whichever database you pick, uploaded files are stored on the filesystem at
`CARAVEL_UPLOAD_DIR` — not in the database, and not in object storage. That is
why [Backup and restore](../running/backup.md) insists on backing up the
database and the upload directory *together*.

## Test-only variables

These exist for the test suite and have no effect on a running instance. They
are listed so that seeing one in a shell history is not a mystery.

| Variable | Purpose |
|---|---|
| `CARAVEL_TEST_DB_DRIVER` | Set to `postgres` to run `go test ./...` against Postgres instead of SQLite — see `make test-postgres` |
| `CARAVEL_TEST_DB_DSN` | The Postgres server those tests create a schema in, per test |
| `CARAVEL_LIVE_PROBE` | Set to `1` — together with a real `CARAVEL_SEARCH_KEY` — to run the hand-driven probe in `internal/assist/locate_live_test.go`, which asks the real OpenStreetMap and a real places search (Serper, or Brave with `CARAVEL_SEARCH_PROVIDER=brave`) where a list of places is and reports how often they disagree. It makes paid, outbound calls, so it needs both variables and skips silently without them |
