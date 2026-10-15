# bottled-fb-messenger

A Facebook Messenger client as an OpenHost app. It logs in to your Facebook account with
[mautrix-meta](https://github.com/mautrix/meta)'s Messenger connector, keeps every conversation in a sqlite database
on your server, and puts a web chat UI on top.

## using it

1. **Log in.** The recommended way is to hand over the session of a browser where you're logged in: open
   messenger.com, open the developer tools' Network tab, reload, right-click the first request and *Copy as cURL*,
   and paste that into the app. (It needs the `c_user`, `xs` and `datr` cookies; pasting them individually, as a
   cookie header or as JSON also works.) Don't log out of that browser session afterwards, as that signs this server
   out too. Logging in with your email/phone and password through Messenger's mobile-app API is also offered, and
   may ask for a 2FA code or for you to approve the login on another device.
2. **History.** To keep this server's traffic like someone using Messenger normally, it syncs only the first few
   pages of your chat list (slowly), and each chat brings its last ~20 messages when it first appears here; after
   downtime, up to 200 missed messages per chat are caught up. Older chats appear when there's new activity in them,
   or when you open them with *New chat*. Older history isn't fetched (`Queue.Enabled` in
   `internal/messenger/service.go` would turn that on: 100 messages per chat every 20 seconds, all the way back).
3. **Start a chat.** *New chat* lists people from your chats here, and can search Messenger for anyone else.
   Encrypted one-to-one chats with no recent activity may not be in the list until you open them this way.
4. **Import encrypted chat history (optional).** End-to-end encrypted chats (most one-to-one chats now) only get
   messages from after this server logged in. To fill in what came before: on messenger.com, open Privacy & safety ›
   End-to-end encrypted chats › Message storage › *Download secure storage data*, and upload the zip in settings ›
   *Import encrypted chat history*. The export identifies people only by display name and has no message IDs, so
   each chat is matched to an existing conversation by name (you review the matches before importing), and
   messages are deduplicated against what's already here by author, text and time. Many encrypted one-to-one chats
   aren't here until there's new activity in them (the connector's chat-list sync doesn't include them), so for a
   chat with no match the importer looks the person up, among people known from other chats or with Messenger's
   search, and offers to open your Messenger chat with them and import into it. Only an exact, unambiguous name
   match is suggested; otherwise the chat is skipped unless you choose, or you can put it in a read-only
   conversation holding just the imported history. Importing the same export again changes nothing.
   If the export has anything the importer doesn't recognize (unknown fields, message types or files, or messages it
   would drop), the review lists it and the import only runs if you confirm leaving that data out.
5. **Chat.** Text, photos/videos/files, replies, reactions, edits and unsending work in both directions; read
   receipts and typing indicators show up live. Search covers all stored messages.

If Meta ends the session (eg you changed your password, or logged out everywhere), the app says so and offers to log
in again; the stored chats are kept and carry on once you're back in.

## how it works

mautrix-meta is a Matrix bridge, built on [mautrix-go's bridgev2](https://pkg.go.dev/maunium.net/go/mautrix/bridgev2)
framework. A bridgev2 bridge is split in two: a *network connector* that speaks the remote protocol (here
mautrix-meta's `MetaConnector`, used unmodified as a library), and a *Matrix connector* that normally talks to a
homeserver. This app replaces the second half:

- `internal/localmx/` implements bridgev2's `MatrixConnector` without Matrix. Where the bridge would create a room,
  set its name or members, send a message, react, redact, or batch-send history to a homeserver, this writes to the
  message store instead. Rooms are conversations, ghost users are people, the bridge's single user is you (and your
  "double puppet", for things you do on other devices), and uploaded media goes into a content-addressed file store.
  Event IDs for messages are derived from Meta's message IDs, so a message delivered twice (live and by backfill, or
  again after a restart) is stored once.
- `internal/store/` is the message store (`schema.sql`), modelled on bottled-signal-client's: people,
  conversations, messages (with their parts, edits, reactions and read receipts), attachments, full-text search,
  and a raw copy of every event as the bridge delivered it.
- `internal/messenger/` sets up the bridge (config in `service.go`), drives logins, and turns UI actions into the
  Matrix-shaped events the bridge expects from a client.
- `internal/importer/` imports the secure storage export. The zip is uploaded in 8MB chunks (the OpenHost router
  buffers request bodies in memory) to the temp dir, resumably, and deleted once imported.
- `internal/web/` is the HTTP API and the UI (plain JS modules embedded in the binary, no build step), with live
  updates over SSE (`/api/events`).

Everything bridgev2 and mautrix-meta keep for themselves (the Messenger session, end-to-end encryption keys for the
encrypted chats, which go over a WhatsApp-based protocol, ID mappings, the backfill queue) is in the separate
`bridge` sqlite database. Losing it means logging in again, and messages already stored would be fetched again and
deduplicated. The `main` database and `$OPENHOST_APP_DATA_DIR/attachments` are the message history itself.

Message lifecycle follows Messenger's: unsent messages leave a placeholder with the content removed, edits keep their
history, and messages in disappearing chats are deleted when their timer runs out. A chat deleted on Messenger is
hidden here but its history is kept, since the bridge also deletes chats it replaces (eg when a chat moves to
end-to-end encryption).

## limitations

- End-to-end encrypted chats only have messages from after this server logged in, unless you import an export (see
  above): their earlier history lives in Messenger's encrypted backup, which mautrix-meta can't read. The export
  has no replies, edits or read state, so imported messages don't either.
- Login steps that need a full browser (captchas, "log in with Google") can't be completed here; use cookies.
- No calls. Polls, stories, and Marketplace or community chats are stored as the bridge represents them (often as
  text), and community chats are hidden from the list.
- Logging in to a different Facebook account keeps the first account's chats in the list.

## development

The app is Go (mautrix-meta and bridgev2 are Go libraries). Python is used only for the container tests.

```bash
just setup   # go deps, the test harness, pre-commit hooks, and the playwright chromium browser
just seed    # fill ./dev-data with sample chats, to look at the UI without a Messenger account
just run     # run locally on http://localhost:8080 with its data in ./dev-data
just test    # Go tests, then the container tests
just check   # gofmt, go vet, ruff
```

Go builds need `-tags sqlite_fts5` (FTS5 for search); the justfile sets `GOFLAGS` for that.

`internal/messenger/bridge_test.go` runs the real bridgev2 portal logic and the local connector against a fake
network connector, covering incoming messages, your own messages from other devices, reactions, edits, read
receipts, unsending, group membership, history backfill, and sending (including failures and retries).
`tests/test_app.py` uses the OpenHost test harness and needs podman.

## license

AGPL-3.0, as it links mautrix-meta (AGPL-3.0).
