# Plan: shared bridge core, then WhatsApp and Instagram apps

Status: agreed with the user (option "2": a shared Go module in its own repo, plus a thin app repo per network).
Written at the end of the session that built bottled-fb-messenger; meant to be executed by a fresh agent.

## Decisions (asked 2026-10-15)

1. **Repos:** `cloud-in-a-bottle` org, private: `bottled-bridge-core`, `bottled-whatsapp`, `bottled-instagram`.
2. **Deploying:** none. Build and test everything locally only; the user deploys.
3. **WhatsApp history:** request full history from the phone at link time.
4. **Importers:** none for WhatsApp or Instagram for now. WhatsApp history comes from the linked-device history
   sync; Instagram isn't end-to-end encrypted, so its history can be loaded from the network on demand.

## Status (2026-10-15, end of the overnight session)

All four phases are built and tested locally; nothing is deployed. Repos (private, cloud-in-a-bottle):
bottled-bridge-core (main), bottled-whatsapp (main), bottled-instagram (main), and this repo's `shared-core` branch
(not merged: merging and redeploying `fb-messenger` restarts the live Messenger session).

Where the build differs from the plan below:

- **Core as a copy, not a module download.** OpenHost builds have no GitHub credentials, so a private module can't be
  fetched in the Dockerfile. Each app has `core/` (a copy of a pushed core commit, recorded in `core/COMMIT`) and a
  `replace` to it; `just sync-core <ref>` refreshes both. If the core repo is made public, drop `core/` and the
  replace: go.mod already requires the matching pseudo-version.
- **Importer stays in this app.** With no WhatsApp/Instagram importers planned, the importer isn't split into a
  framework. Instead the core's web server takes app routes (`Server.Handle`) and settings sections
  (`Branding.Extensions`, a JS module), and the store keeps the generic import helpers.
- **On-demand history** (`bridge.Service.LoadOlder`, Instagram's "Load earlier messages from Instagram"): one backfill
  page per click through bridgev2's own backfill task, with the queue itself off.
- **WhatsApp history** uses the backfill queue: for WhatsApp it reads the phone's one-time history transfer from the
  bridge database (no network requests except media downloads), and without it the connector deletes all but each
  chat's latest messages from the transfer.

Not verified (needs real accounts): a WhatsApp link and history transfer, an Instagram login, and on-demand history
against Instagram. The full-history request values (`fullHistory*` in bottled-whatsapp's connector.go) are educated
guesses: the connector only sends them if all three are set.

## Phase 1: `bottled-bridge-core` (new repo, Go module)

Move the network-agnostic code out of bottled-fb-messenger (`internal/` → exported packages). About 80% of the
code is generic; what's Messenger-specific is listed in Phase 2.

| Package | From | Changes |
|---|---|---|
| `localmx` | `internal/localmx` | none needed: it already doesn't know the network |
| `store` | `internal/store` | rename `people.fbid` → `remote_id` (see migration below); importer helpers stay generic |
| `files`, `events`, `config` | same | none |
| `bridge` (was `messenger`) | `internal/messenger/{service,login,send,chats}.go` | take a `bridgev2.NetworkConnector` plus an options struct instead of building `MetaConnector`. Transaction IDs via the `bridgev2.TransactionIDGeneratingNetwork` interface when implemented, else random. Keep `bridgeConfig()`'s conservative settings as defaults the app can override. |
| `importer` | `internal/importer/{manager,plan,run,unrecognized}.go` | split: the generic part (chunked resumable upload, plan/review, matching, dedupe, "start chat" for unmatched DMs, the unrecognized-data gate) becomes a framework; each app supplies a parser that turns its export into the generic `thread`/`message` model plus its list of unrecognized findings |
| `web` | `internal/web` | generic API and UI. App supplies branding (name, accent color, icon, help texts) and optional hooks: extra login renderers (WhatsApp needs a QR/pairing-code display), whether an importer exists, and a people-search provider |
| test harness | `internal/messenger/bridge_test.go` (fake network) | move to core as a reusable test helper; the tests there are the core's regression suite |

**Schema migration.** The deployed fb-messenger database has `people.fbid`. There is no migration framework yet:
add a `schema_version` key in `kv` and ordered migrations in the store (`ALTER TABLE people RENAME COLUMN fbid TO
remote_id`, FTS triggers unaffected). Test the migration against a database produced by the current code (run
`just seed` on the pre-refactor commit, keep the `dev-data` dir, then open it with the new code).

**Versioning.** Apps import the core by Go pseudo-version. Use a `go.work` locally to develop core and an app
together, but commit apps against a pushed core version (no `replace` to a local path). Each app's go.mod pins its
own mautrix-go; the core must compile against each app's version. They track mautrix-go closely, so keep the
core's use of bridgev2 to stable interfaces.

## Phase 2: refactor bottled-fb-messenger onto the core

What stays in the app: `main.go` wiring, Meta connector config (`ThreadBackfill` 3 pages / 15s, connector defaults
from `connector.ExampleConfig`), cookie parsing (`cookies.go`), the Messenger people search (`SearchPeople` sends
`socket.SearchUserTask` itself, because the connector's `SearchUsers` drops existing-chat results, see below), the
secure-storage export parser, branding and help texts. Behaviour must be identical: all existing tests pass,
same API, same UI. Deploy only with the user's OK.

## Phase 3: `bottled-whatsapp`

- Connector: `go.mau.fi/mautrix-whatsapp/pkg/connector` (check the current module path and its replace
  directives, which aren't inherited from dependencies: copy them into our go.mod, as was needed for mautrix-meta's
  `github.com/imroc/req/v3` replace).
- Login: QR code and phone-number pairing code, both `display_and_wait` steps. Render the QR in the browser (vendor
  a small QR library under `static/vendor/`, or render a PNG server-side). No cookies/password flows.
- History: WhatsApp pushes history to a newly linked device once (history sync); the bridge turns it into backfill.
  Configure per the user's answer. Keep the backfill queue off like Messenger.
- Encrypted media decryption and voice notes: whatsmeow handles it; check whether ffmpeg is needed for anything the
  browser can't play (Messenger chose no ffmpeg; WhatsApp voice notes are Ogg Opus, which modern browsers play).
- Importer: WhatsApp's per-chat "Export chat" zip (`_chat.txt` + media). The text format is locale-dependent
  (date formats, 12/24h, RTL marks, "<Media omitted>"), so parse strictly and report anything unparsed through the
  unrecognized-data gate. Phone numbers or contact names identify people; match chats by those.

## Phase 4: `bottled-instagram`

- Connector: it's in the same module as Messenger: `go.mau.fi/mautrix-meta/pkg/igconnector`, with
  `cmd/mautrix-instagram` as the reference main. mautrix-meta's own Messenger bridge dropped Instagram; the
  separate Instagram build uses igconnector.
- Login flows: see `igconnector/login*.go` (native/mobile, web, cookies). Instagram is quicker than Facebook to
  challenge or block automated use: start even more conservative (smallest thread sync, no backfill queue, small
  initial message count), and tell the user the risk before they log in.
- Importer: Instagram's "Download your information" JSON (`your_instagram_activity/messages/inbox/*/message_*.json`).
  Known quirk: strings are UTF-8 bytes mis-encoded as Latin-1 escapes and need re-decoding. Verify against the real
  sample.

## Things learned building bottled-fb-messenger (save time)

- **Toolchain:** Go is at `~/.local/go/bin` (on PATH via `~/.bashrc`/`~/.profile`, but the agent's shell doesn't
  load those: `export PATH=$HOME/.local/go/bin:$PATH`). `/usr/local` is wiped on workbench redeploys. Builds and
  tests need `GOFLAGS=-tags=sqlite_fts5`. The pre-commit hooks run gofmt and go vet, so Go must be on PATH when
  committing. Playwright for screenshots: `~/workspaces/bottled-signal-client/main/.venv/bin/python`.
- **Podman in the workbench:** publish ports with `-p` to curl a container. The OpenHost harness
  (`uv run pytest`) previously failed with "cannot set hostname when running in the host UTS namespace"; the
  workbench notes now say to run it with the `OPENHOST_*` env vars unset:
  `env $(env | grep -oE '^(OPENHOST|BOTTLE)_[A-Z_]+' | sed 's/^/-u /') uv run pytest`. If it still fails, report it
  rather than working around it (repo `claude.md` rule).
- **oh CLI:** `oh curl <url>` (no curl flags like `-s`); `oh app reload <app> --update --wait --instance
  host.zackpolizzi.com`; `oh app logs <app> --instance …`. The Messenger app is deployed as `fb-messenger`.
- **Logging:** log at info. mautrix-meta's parser logs through zerolog's *global* logger (hundreds of harmless
  "Failed to set int64" lines per sync), so set `zlog.Logger` to the app logger at error level. Trace logging writes
  message contents to the logs.
- **Traffic and account safety** (the user cares a lot): the backfill queue is off; initial messages per new chat
  20; catch-up 200; Meta's thread-list sync limited to 3 pages, 15s apart. Before changing anything that makes
  requests, think about whether a normal client would do the same.
- **bridgev2 settings that matter:** `PortalEventBuffer: 0` (store each event before acking), `CleanupOnLogout`
  disabled (logging out keeps history), `SendReconnectWait` 30s, `BatchSending: true` in the Matrix capabilities
  (enables backfill via `BatchSend`), deterministic event IDs (`localmx.MessageEventID`) so redelivered messages
  are stored once, owner's "double puppet" = `NewUserIntent` returns the owner intent.
- **Messenger-specific discoveries:** encrypted DMs often aren't in the connector's inbox sync (only sync group 1),
  so chats appear on activity; people you already chat with come back from Messenger's search as *thread* results
  (`OtherUserId` set, `CanViewerMessage` false), which the connector's `SearchUsers` filters out; ~57 attachments in
  unencrypted group chats arrived with no URL ("Unrecognized generic attachment type"), cause not yet investigated.
- **Importer policy** (user request): anything in an export the importer doesn't recognize (unknown fields, types,
  files, messages it would drop) is listed in the review, and the import only runs if the user confirms leaving it
  out. Re-importing is idempotent (content-derived IDs). Unmatched DMs: look the person up and offer to open the
  real chat; suggest only an unambiguous person you already chat with or are connected to; never strangers.
- **User preferences:** fail loudly over best-effort; small files; no `any` unless needed; structs not maps for
  JSON; ask before redeploying a live app or anything widening public access; never commit export data (`*.zip`
  is gitignored).
