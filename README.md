rssFetcher
==========

RSS/Atom fetcher with a small admin UI. Feeds, categories and news items are
stored in MongoDB; a background loop refreshes the feeds and upserts the newest
items.

## Run

```sh
go build -o rssfetcher rssfetcher.go

MONGO_URI=mongodb://127.0.0.1:27017/news ./start-local.sh   # dev
MONGO_URI=mongodb://... ./start-prod.sh                     # prod restart
```

The scripts stay in the foreground, which is what a supervisor wants: systemd
(`Type=simple`) and containers need to own the process itself, and `exec` means
Ctrl-C, `docker stop` and `systemd stop` all reach the server instead of a
wrapper shell. To start one by hand from an ssh session, ask for the detached
mode instead:

```sh
RSSFETCHER_BACKGROUND=true ./start-prod.sh
#   rssfetcher started in the background (pid 69082), listening on 0.0.0.0:9200
#     logs: tail -f rssfetcher.log
#     stop: kill $(cat run/rssfetcher.pid)
```

That runs the server under `nohup`, writes its pid to `run/rssfetcher.pid`
(the script refuses to start a second instance while that pid is alive) and
appends output to `rssfetcher.log`. Both paths are git-ignored.

### Keeping it running after you log out

`nohup` (what `RSSFETCHER_BACKGROUND=true` uses) ignores `SIGHUP`, which is what a
logout sends, so the server survives closing the terminal. Verified: after the
start the process has no controlling terminal and is parented to `init`, and it is
still answering requests after `kill -HUP <pid>`.

That is not the same as running as a service, and two things will still bite:

* nothing starts it after a reboot;
* on a systemd host, a login session with `KillUserProcesses=yes` (the default on
  some distributions) terminates whatever is left when the session ends, and that
  arrives as `SIGTERM`, which `nohup` cannot ignore. `loginctl enable-linger $USER`
  keeps your session alive, but a service is the honest answer.

So there is a unit file. It runs the binary in the foreground (`Type=simple`)
because systemd must own the process to restart it and to collect its stdout in
the journal, and it reads credentials from a file rather than `ExecStart`:

```sh
sudo install -d /etc/rssfetcher
sudo install -m 600 deploy/env.example /etc/rssfetcher/env   # then edit it
sudo install -d /opt/rssfetcher && go build -o /opt/rssfetcher/rssfetcher rssfetcher.go
sudo cp deploy/rssfetcher.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now rssfetcher
journalctl -u rssfetcher -f
```

`RSSFETCHER_BACKGROUND` must stay out of the unit: detaching the server from under
its supervisor makes systemd think the service exited and leaves the real process
untracked. `TimeoutStopSec` in the unit is deliberately longer than the fetch cycle
deadline, because shutdown waits for an in-flight bulk write to finish, and a
`SIGKILL` there is how a feed ends up half stored.

A third option, if you just want it up while you work on the box: `tmux new -s
rssfetcher` (or `screen`) and run `./start-prod.sh` inside it — the session
survives the disconnect, and you get the log in the foreground anyway.

Credentials come from the environment, and the recommended place to keep them is
a `chmod 600` `.env` file, which is git-ignored (`deploy/env.example` is the
template with nothing in it):

```sh
set -a; . ./.env; set +a; ./start-prod.sh
```

Prefer that over `export $(xargs < .env)`, which word-splits values containing
spaces or quotes and mangles passwords. The scripts `export` the values and
deliberately do **not** pass them as flags: argv is world readable through
`ps(1)` and `/proc/<pid>/cmdline`, so `-address`, `-admin-password` and
`-auth-secret` on a command line would publish the mongo credentials, the admin
password and the CSRF secret to every local user (and into shell history).

Or directly, for a run with no secrets involved:

```sh
./rssfetcher -address mongodb://127.0.0.1:27017 -database news -listen :9200
```

| flag                 | default                     | meaning                                                            |
| -------------------- | --------------------------- | ------------------------------------------------------------------ |
| `-address`           | `$MONGO_URI`, else `mongodb://localhost:27017` | MongoDB connection URI (`mongodb://` or `mongodb+srv://`) |
| `-database`          | `news`                      | database name (the database in the URI wins)                        |
| `-listen`            | `:9200`                     | HTTP listen address                                                 |
| `-env`               | `dev`                       | `dev` refreshes every 2m, `prod` every 20m                          |
| `-interval`          | `2m` dev / `20m` prod, and `80s` in `start-prod.sh` | how often a cycle runs                |
| `-interval-jitter`   | `10s` / `2m`                | random ± spread on the interval, so a restart does not hit every publisher at once |
| `-no-jitter`         | `false`                     | poll on an exact interval (a duration flag cannot tell "0" from "unset", so this is a boolean) |
| `-fetch-timeout`     | `2m`                        | deadline of one fetch cycle, independent of `-interval`              |
| `-check-timeout`     | `30s`                       | how long a "check now" request in the UI may take                    |
| `-honour-feed-ttl`   | `true`                      | skip a feed until the `<ttl>` it published has passed                |
| `-max-feed-ttl`      | `0` (no cap)                | ceiling on that window, e.g. `15m` - a publisher asking for a week otherwise means a week |
| `-max-items-per-feed`| `25`                        | newest items stored per feed                                        |
| `-allow-private-urls`| `false`                     | let feeds resolve to loopback/RFC1918 addresses (SSRF guard off)     |
| `-templates`         | *(embedded)*                | read templates from disk instead                                    |
| `-fetch-on-start`    | `true`                      | refresh once while booting                                          |

## Fetching

The loop polls every active feed with a bounded concurrency (8 at a time), and
each cycle is a single pass:

* **Conditional GET.** The `ETag` / `Last-Modified` of the last successful fetch
  are stored on the feed and sent back as `If-None-Match` / `If-Modified-Since`.
  A `304` costs one small response and writes nothing - which also means raising
  `-max-items-per-feed` only takes effect on the next fetch that actually returns
  a body, and clearing `etag`/`lastModified`/`fetchedAt` on a feed document is how
  you force one.
* **Per feed `<ttl>`.** A publisher that says "refresh hourly" is skipped until
  that window has passed, even when `-interval` is shorter (`-honour-feed-ttl
  false` to ignore it).
* **Newest N.** Parsers collect up to 200 items and the newest
  `-max-items-per-feed` (by publication date) are upserted, so a feed that lists
  its oldest entries first is not the one that gets stored.
* **Relative references** are resolved against the feed URL, both links and
  identifiers — a bare `/news/1` guid would otherwise collide with `/news/1` of
  every other publisher. An opaque guid (`tag:…`, `urn:…`, a bare number) is kept
  verbatim or namespaced with the feed URL, respectively.
* **One subscription per URL.** Adding a feed whose URL is already subscribed is a
  `409` with a plain message, not a second row polled alongside the first.
* **SSRF guard.** Hosts are resolved before dialling and loopback, RFC1918,
  link-local (including `169.254.169.254`) and unique-local addresses are
  refused; redirects are re-validated. Point the fetcher at an internal service
  on purpose with `-allow-private-urls`.
* **Errors are reported.** A cycle in which feeds failed returns an error and
  logs it, instead of printing a healthy summary either way.

## Feed status

Every fetch attempt writes its result onto the feed document, so a broken
subscription is visible in the admin UI instead of only in the server log:

| field         | meaning                                                            |
| ------------- | ------------------------------------------------------------------ |
| `lastError`   | why the last attempt failed, cut to 400 bytes (the log keeps it all) |
| `lastErrorAt` | when that happened                                                  |
| `failures`    | consecutive failures, so "newly broken" differs from "broken for a week" |
| `okAt`        | the last attempt that worked                                         |
| `lastItems`   | how many *new* items the last fetch with a body wrote (a re-fetch of known items writes none) |

A feed that is not polled is explained as well: when `-honour-feed-ttl` is on, a
row whose publisher asked for more time says `next poll in 15m`, using the same
`-max-feed-ttl` cap the loop applies. Without that line a row that has not moved
in an hour is indistinguishable from a broken one.

The feed list shows a `failing` badge with the message, an `ok` badge with the
item count and fetch time, or `never checked` for a feed that has not been polled
yet. The summary line counts them - `6 broken of 8 subscriptions` - and
`/view/?status=broken` lists only the ones needing attention.

Each row has a **check now** button, which fetches that single feed immediately
and reports the outcome (`checked yle concepts: 20 items`,
`checked is.fi esports: still failing: rss: got status 404 ...`). It is a POST, it
carries the CSRF token, it is bounded by `-check-timeout`, and it records the
result the same way a cycle does - so the sequence fix URL → check → green badge
happens without waiting for the next interval. A check that fails increments
`failures`, because it was an attempt.

## Analytics

`/analytics/` (in the nav, behind the login) shows what has been clicked on the
news site. The click events are written by **newsfeedreader** - the public site
- to the `clickcollection`, one document per click, with the item snapshot
(title, link, source, language, category), the UTC timestamp, how the click was
captured (`via: server` for the site's redirect endpoint, `via: client` for the
browser's beacon), the uutispuro page and referrer, and the visitor's user agent
and IP. This process only reads them; it never writes clicks.

The page shows, for a selectable range (7, 30 or 90 days, default 30):

* summary cards - all-time clicks, clicks in the range, clicks today (UTC),
  distinct articles clicked, and the server/client capture split;
* a daily bar chart (plain SVG - the admin UI runs no JavaScript);
* the most clicked titles, sources, categories and languages in the range;
* the newest individual clicks, with every field above, so a single click can
  be inspected rather than only counted.

Article links in the tables are rendered only when they are `http(s)` URLs, so
a feed that stored something exotic in a link cannot turn the admin UI into a
vector. Days with no clicks are drawn as zero-height gaps rather than hidden.

## Login

The admin UI requires a session cookie. **Neither the username nor the password
is stored in this repository or compiled into the binary** - the account is
configured through the environment, and the password is kept only as a **scrypt**
verifier (`scrypt$N$r$p$salt$hash`, N=32768, r=8, p=1, 32 byte key) in the
`usercollection` collection:

| | default | source |
| --- | --- | --- |
| username | *none* | `-admin-user` / `RSSFETCHER_ADMIN_USER` |
| password | *none* | `-admin-password` / `RSSFETCHER_ADMIN_PASSWORD` |

So the first start looks like this:

```sh
RSSFETCHER_ADMIN_USER=ops RSSFETCHER_ADMIN_PASSWORD='choose-one' MONGO_URI=mongodb://127.0.0.1:27017 ./start-local.sh
```

Leave the password out and the first start that has to create the account
generates a random 26 character one and prints it **once**:

```
rssfetcher: created admin user "ops"; only its scrypt hash is stored, never the password
rssfetcher:   password: 4KQZHTSY7MVB3DGNPXUWCEJRKF
rssfetcher: shown once and not recoverable from the database; change it in the admin UI, or set -admin-password / RSSFETCHER_ADMIN_PASSWORD
```

Copy it, log in, and set your own via the "Change password" panel. Later starts
print nothing, because the account already exists.

With no username configured nothing is seeded, which is not an error: the feed
fetcher needs no login at all, and an install whose accounts already exist in
the database runs fine without the variable. If the database holds **no**
account either, the start-up log says so explicitly, since the UI would
otherwise just be unreachable.

* Seeding is idempotent: an existing account is **never** overwritten, so
  rotating the password from the "Change password" panel survives restarts.
* Changing the password drops every session of that account (TTL'd
  `sessioncollection` documents; only the SHA-256 of the cookie value is stored).
* Sessions: `HttpOnly`, `SameSite=Lax`, `Path=/`, 12h lifetime (`-session-ttl`).
  An active session is renewed once half of that lifetime remains — the threshold
  is relative, so a short TTL still gets one renewal instead of one write per page
  view. When the store extends the deadline the cookie is re-issued with the same
  `-session-ttl` (it used to keep the expiry and the cookie disagreed). Add
  `-cookie-secure` behind TLS. Expired sessions are removed by MongoDB through a
  TTL index.
* Every state change is POST-only and carries a per-session CSRF token (HMAC of
  the session id, signed with `-auth-secret` / `RSSFETCHER_AUTH_SECRET`; a random
  one is generated per start when unset, which invalidates open forms on restart).
* Failed logins are throttled per client (5 per 5 min by default, then an
  exponential backoff). `-trust-proxy` makes the throttle use `X-Forwarded-For` —
  only enable it behind a proxy that sets that header.
* Unknown usernames and wrong passwords return the identical 401 response.

**Rotating a password you already seeded.** Seeding never overwrites, so change
it from the "Change password" panel after logging in. If you cannot (or would
rather not) log in with the old credential, replace the account instead; `<user>`
is the username currently stored in `usercollection`:

```sh
# rename the account, keeping its password hash, then rotate via the UI
mongosh --quiet news --eval 'db.usercollection.updateOne({username: "<user>"}, {$set: {username: "ops"}})'

# ...or drop it; the next start with RSSFETCHER_ADMIN_USER set creates it fresh
mongosh --quiet news --eval 'db.usercollection.deleteMany({username: "<user>"})'
```

`start-prod.sh` requires `RSSFETCHER_ADMIN_USER`, `RSSFETCHER_ADMIN_PASSWORD` and
`RSSFETCHER_AUTH_SECRET` in the environment and refuses to start without them;
`start-local.sh` forwards both variables when set and prints a random password
when the account is created.

## Assets and templates

`public/tmpl` is gone: the HTML (`app/handler/tmpl/*.html`) and the stylesheet
(`app/handler/static/style.css`) are embedded in the binary with `go:embed` and
served from `/static/style.css`. Pass `-templates <dir>` to render on-disk
templates instead (handy for tweaking the markup without a rebuild).

## Upgrading from the first version

**The polling cadence changed, and this is the one to read.** The original
`start-prod.sh` passed no `-interval`, so it inherited the binary's `-env prod`
value of **80 seconds**. The rewrite made the prod default 20 minutes and the
script passed `-interval ${RSSFETCHER_INTERVAL:-6h}` on top, and
`-honour-feed-ttl` then pushed individual feeds out further still - so feeds
appeared to update only at restart. The script now defaults to the 80 seconds it
always had, with `-max-feed-ttl 15m` so a publisher cannot hold a feed back for a
day. If you are upgrading and want the old behaviour exactly:

```sh
RSSFETCHER_INTERVAL=80s RSSFETCHER_MAX_FEED_TTL=0 ./start-prod.sh   # ttl honoured, capped never
RSSFETCHER_IGNORE_FEED_TTL=true ./start-prod.sh                     # poll every feed every cycle
```

`-interval-jitter` is now clamped to a quarter of the interval when it is left
alone, so lowering `-interval` cannot fail to start the process. An explicitly
given jitter that is too large is still refused, because that is a mistake rather
than a default.


Two stored fields changed shape, and both are self-healing on the next fetch:

* `feedcollection` gained `etag`, `lastModified`, `fetchedAt` and `ttl`. Feeds stored
  before this have none of them, so they are fetched unconditionally once and the
  validators are recorded from then on.
* `feedcollection` also gained the status fields `lastError`, `lastErrorAt`,
  `failures`, `okAt` and `lastItems`. They are absent on old documents, which the UI
  renders as `never checked`; the first fetch of that feed fills them in.
* `newscollection.rssGuid` for feeds that published **relative** identifiers changes
  from `/news/1` to `<feed url>|/news/1`. The old document is not deleted: the item
  simply appears once more under its namespaced guid. To clean up afterwards:

  ```sh
  # guids that are still a bare path (the old, colliding shape)
  mongosh --quiet news --eval 'db.newscollection.deleteMany({rssGuid: {$regex: "^/"}})'
  ```

  Feeds whose guids were already absolute URLs are unaffected.

## Test

```sh
go test ./...          # mongo dependent tests skip when no mongod is reachable
go test -race ./...
MONGO_TEST_URI=mongodb://127.0.0.1:27017 go test ./app/mongo/   # throwaway db
```
