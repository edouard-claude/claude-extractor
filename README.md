# claude-extractor

**Own your Claude data. All of it.**

claude.ai has no real export. The built-in one mails you a flat dump of your
conversations — no projects, no project knowledge, no attachments, no uploaded
files. Everything you've built inside Claude (Desktop, iOS, web — it's all the
same account) stays locked in.

`claude-extractor` pulls **everything**, as raw JSON and original files,
neatly grouped by project:

```
claude-export/
├── projects/
│   └── My-Project_019b07bc/
│       ├── docs.json              # project knowledge (full text)
│       ├── conversations/         # every conversation, raw JSON
│       └── files/                 # PDFs, images, uploads — the real bytes
├── no-project/
│   ├── conversations/
│   └── files/
└── _raw/                          # untouched API responses
```

Conversation dumps include the full message tree, tool calls, and the complete
extracted text of every attachment (`.md`, `.txt`, `.docx`, `.sql`, …).
Binary uploads (PDFs, images) are downloaded next to them. Runs are
**incremental**: interrupt it, rerun it, it picks up where it left off.

Your data, on your disk, greppable, diffable, backed up. Move between
services, feed it to another model, or just sleep better.

## How it works (the interesting part)

No scraping, no CSS selectors, no password typed into a tool. It drives the
Chrome **already installed on your machine** through the DevTools protocol and
calls the same internal JSON API the claude.ai web app uses — from inside the
page, with your real session cookies.

Three walls stand in the way, and this is how we get past them:

1. **Chrome ≥ 136 refuses remote debugging on your default profile.** So we
   clone your profile with APFS copy-on-write (`cp -c`) — instant, ~0 extra
   disk — and drive the clone. Your real Chrome can stay open.
2. **Automation flags log you out.** Headless toolkits launch Chrome with
   `--use-mock-keychain`, which silently breaks cookie decryption on macOS
   (hello, login screen). We launch Chrome bare, like a real user's browser.
3. **Google blocks SSO in robot browsers** ("This browser may not be
   secure"). Irrelevant here: your session is already in the cloned profile,
   so there is nothing to sign in to.

## Prerequisites

- macOS (APFS) — Linux works with a slower profile copy
- [Go](https://go.dev) 1.21+
- Google Chrome, signed in to [claude.ai](https://claude.ai)

## Quick start

```bash
git clone https://github.com/<you>/claude-extractor && cd claude-extractor
go run main.go
```

A Chrome window opens — already logged in — and the export streams to
`./claude-export/`. That's it.

## Options

| Flag        | Default          | What it does                                      |
|-------------|------------------|---------------------------------------------------|
| `-out`      | `./claude-export`| output directory                                  |
| `-pause`    | `400ms`          | delay between API calls (be gentle)               |
| `-isolated` | off              | empty dedicated profile instead of the clone (you log in manually in the window — use email + code, not Google SSO) |
| `-chrome`   | auto-detected    | path to the Chrome binary                         |
| `-profile`  | `~/.claude-export-profile` | where the cloned/dedicated profile lives |

All organizations with chat access on your account are exported (API-only
console orgs are skipped automatically).

## Make targets

```bash
make build   # compile the binary
make zip     # source-only archive (your exports can never leak into it)
make clean
```

## Disclaimer

Unofficial tool, not affiliated with Anthropic. It accesses **your own data**
through **your own session**, at a deliberately polite request rate. The
internal API may change without notice. Use at your own risk.
