> [!WARNING]
> Potok is in active development. Expect breaking changes before 1.0.

# Potok

**Potok** is a self-hosted, command-line tool for backing up and syncing [Obsidian](https://obsidian.md/) vaults with end-to-end encryption. Your notes stay yours: the server never sees your passphrases or your unencrypted files.

For more detail, check out the [Potok Docs](https://potok-docs.vercel.app/).

## Features

- **End-to-end encryption.** Files are encrypted on your device before they are uploaded. The server stores only ciphertext, and it cannot tell file names or contents apart.
- **Self-hosted.** Run your own server: one Go binary and a SQLite database. No third-party cloud.
- **Multiple vaults.** Each vault has its own passphrase and syncs on its own.
- **Safe multi-device sync.**
  - Pull merges remote changes without losing local ones: conflicting edits are kept side by side, and deletions follow you.
  - Push only uploads files that changed.
- **Automatic sync.** `potok watch` pushes your edits seconds after you make them and brings in other devices' changes, and it rides out server outages.
- **Cross-platform.** Windows, macOS and Linux, including vaults synced between them. File names that one OS cannot store are skipped there and kept on the server.
- **Secure key storage.** Passphrases and API keys live in your OS keyring (Windows Credential Manager, macOS Keychain, Linux Secret Service).
- **Free and open source.** No file count limits and no paywalls.

## Commands

| Command | Description |
|---|---|
| `potok init` | Set the server URL and API key |
| `potok vault-add <name>` | Register a local folder as a vault |
| `potok vaults-list` | List vaults registered on this device |
| `potok vault-remove <name>` | Forget a vault on this device (local files and server copy are untouched) |
| `potok remote-list` | List vaults on the server |
| `potok remote-delete <name>` | Delete a vault and all its files from the server |
| `potok push <name>` | Encrypt and upload a vault's changes |
| `potok pull <name>` | Download and merge a vault's changes |
| `potok watch <name>` | Keep a vault in sync automatically until stopped |
| `potok doctor` | Check your config, server, API key and vaults |

## Running the server

### With Docker

```bash
git clone https://github.com/mtiluk/potok.git
cd potok
docker compose up -d
```

This builds a small image (about 20 MB) and starts the server on port 8080.
- **Base:** distroless, static binary, no shell.
- **Hardening:** it runs as an unprivileged user on a read-only filesystem with all capabilities dropped.
- **Data:** the database and the encrypted blobs live in the `potok-data` volume. Back that volume up.
- **Port:** set `POTOK_PORT` to publish on a different host port, e.g. `POTOK_PORT=9000 docker compose up -d`.
- **Open registration:** set `ALLOW_REGISTRATION` in `docker-compose.yml` to `"true"`.
- **Health:** Docker checks it with `potokd healthcheck`, so `docker ps` shows whether it is healthy.
- **Stopping:** `docker compose down` gives in-flight uploads up to 30 seconds to finish.

Without compose:

```bash
docker build -t potok-server .
docker run -d --name potok -p 8080:8080 -v potok-data:/data --restart unless-stopped potok-server
```

Then create the admin account as described under [Create accounts](#create-accounts).

### Build from source

```bash
go install github.com/mtiluk/potok/cmd/potokd@latest
```

Building from source needs Go 1.25 or newer.

### Configure

When running from source, the server reads its settings from environment variables, or from a `.env` file in its working directory:

| Variable | Required | Description |
|---|---|---|
| `ADDR` | yes | Address to listen on, e.g. `:8080` |
| `DATA_DIR` | yes | Folder for the encrypted file blobs |
| `DATABASE_URL` | yes | Path of the SQLite database file, e.g. `/var/lib/potok/potok.db` |
| `ALLOW_REGISTRATION` | no | `true` lets anyone who can reach the server create an account. Default `false` |

```bash
ADDR=:8080 DATA_DIR=/var/lib/potok/blobs DATABASE_URL=/var/lib/potok/potok.db potokd
```

Database migrations run automatically at startup.

The server speaks plain HTTP. Put it behind a reverse proxy that terminates TLS (Caddy, nginx, Traefik) before exposing it to the internet. The API key is sent with every request.

### Create accounts

The first account registered becomes the **admin**. Create it right after starting the server:

```bash
curl -X POST https://potok.example.com/register \
  -H 'Content-Type: application/json' \
  -d '{"email": "you@example.com", "password": "a long password"}'
```

The response contains your `api_key`. It is shown only once, so keep it.

With `ALLOW_REGISTRATION` unset or `false`, later accounts can only be created by the admin. Send the same request with the admin's key:

```bash
curl -X POST https://potok.example.com/register \
  -H 'Authorization: Bearer <admin api key>' \
  -H 'Content-Type: application/json' \
  -d '{"email": "friend@example.com", "password": "another long password"}'
```

### Limits

| | Default |
|---|---|
| Size of one encrypted file | 256 MiB |
| Size of a vault's manifest (the encrypted file list) | 32 MiB |
| Size of other request bodies | 64 KiB |

File versions that no manifest refers to any more are deleted when a client pushes. Versions uploaded in the last 24 hours are kept, so a push still in progress on another device is never broken.

## Using the client

### Install

```bash
go install github.com/mtiluk/potok/cmd/potok@latest
```

### Initialise

```bash
potok init
```

`init` prompts for your server URL and API key and checks them against the server. The URL is saved in the config file and the key in your OS keyring.

### Register a vault

```bash
potok vault-add notes
```

`vault-add` prompts for the vault's folder and an encryption passphrase. This only registers the vault on this device; nothing is uploaded yet.

Use the same vault name and passphrase on every device. The passphrase cannot be recovered: if you lose it, the server's copy cannot be decrypted.

### Push

```bash
potok push notes
```

`push` encrypts the vault and uploads it. The first push creates the vault on the server.

- After that, only files whose content changed are uploaded.
- Files you deleted locally are removed from the server's copy.
- If another device has pushed since this device last synced, the push is refused until you pull. This way nobody's changes are silently overwritten.

### Pull

```bash
potok pull notes
```

`pull` downloads the server's changes into the vault's folder and merges them with yours:

| Here | On the server | Result |
|---|---|---|
| unchanged | changed | Updated, with its original modification time |
| changed | unchanged | Kept; the next push sends it |
| changed | changed | Your version is kept; the other is saved beside it as `name.sync-conflict-<date>-<time>.md` |
| unchanged | deleted | Deleted here, along with any folders that are left empty |
| changed | deleted | Kept, and reported |
| deleted | unchanged | Stays deleted; the next push sends the deletion |

The first pull on a device never deletes anything. Any file that differs from the server's version gets a conflict copy.

To sync by hand, run `potok pull notes` when you sit down and `potok push notes` when you are done. Or let `watch` do it.

### Sync automatically

```bash
potok watch notes
```

`watch` keeps the vault in sync until you press Ctrl+C:

- **Your changes** are pushed a few seconds after you stop editing (`--debounce`, default `5s`). A burst of saves becomes one push, and a long stream of edits is still pushed at least once a minute.
- **Other devices' changes** are checked for every `--interval` (default `1m`), and on every push.
- **Pull first:** every sync pulls before it pushes, so other devices' changes are merged by the rules above, including conflict copies, before anything is sent.
- **Errors:** network errors and server outages are retried with increasing waits (up to 5 minutes), and edits made meanwhile are sent when the server is back.
  - `watch` stops only for problems retrying cannot fix: a wrong passphrase, or a server offering an older or tampered copy of the vault.
- **Manual commands:** you can still run `push` and `pull` while `watch` is running. A per-vault lock keeps them from syncing at the same moment.

To keep it running in the background, start it from your OS's service manager (a systemd user service, launchd agent or Task Scheduler task). `init` and `vault-add` also accept their answers on standard input when no terminal is attached, so setup can be scripted.

### Check your setup

```bash
potok doctor
```

`doctor` checks the config, whether the server is up, whether your API key is accepted, and for each vault:

- whether its folder exists;
- whether its passphrase is stored;
- whether it is on the server;
- whether it still uses the old, memory-hungry key derivation.

## Configuration

### Config file

The config lives in the first of these that applies:

1. `$POTOK_CONFIG_DIR/config.json`
2. `$XDG_CONFIG_HOME/potok/config.json`
3. `~/.potok/config.json` (`%USERPROFILE%\.potok\config.json` on Windows)

```json
{
  "server_url": "https://potok.example.com",
  "vaults": [
    {
      "name": "notes",
      "path": "/home/user/Documents/Obsidian/Notes",
      "last_synced_at": "2026-12-08T20:15:00Z",
      "manifest_generation": 12
    }
  ]
}
```

`manifest_generation` is the newest version of the vault this device has synced. The client uses it to refuse a server that serves an older copy.

Next to the config, `state/` holds one file per vault listing the content hashes from the last sync. Pull uses them to tell your changes from other devices' changes. Deleting a state file is safe: the next pull then just behaves like a first pull.

### Keyring

Passphrases and API keys are stored in your OS keyring under the `potok` service, never in the config file.

| OS | Keyring backend |
|---|---|
| Linux | Secret Service (GNOME Keyring / KDE Wallet) |
| macOS | Keychain |
| Windows | Credential Manager |

| Keyring entry | Value |
|---|---|
| `potok / api-key` | Your server API key |
| `potok / vault:<name>` | Encryption passphrase for that vault |

## Security

- **Encryption.** Every file and the vault's manifest (its list of file names, sizes and hashes) are encrypted with AES-256-GCM before upload.
- **Key derivation.** The key comes from your passphrase through Argon2id with a per-vault salt: 3 passes, 64 MiB, 4 threads.
  - Vaults created by older versions used 2 GiB. They are upgraded automatically on their next push.
- **The server cannot forge or roll back content:**
  - The client checks every downloaded file against the hash recorded in the encrypted manifest.
  - It refuses a manifest older than the one it last synced.
  - It refuses file paths that would land outside the vault folder.
- **API keys** are stored on the server only as hashes. The server never sees passphrases.
- **Accounts.** Registration is closed by default after the first (admin) account.
- **Error messages.** Internal errors are logged on the server, not sent to clients.

## Roadmap

- [x] CLI and local vault management
- [x] OS keyring integration for passphrases and API keys
- [x] Push and pull with end-to-end encryption
- [x] File-level sync: only changed files are uploaded
- [x] Conflict detection and handling
- [x] Cross-platform paths (Windows, macOS, Linux)
- [x] Automatic sync (`potok watch`)
- [ ] Version history
- [ ] Web dashboard for server admins
- [ ] Cross-platform installers
