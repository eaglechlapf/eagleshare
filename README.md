# EagleShare

English | [Deutsch](README.de.md)

A self-hosted service for sharing files. You upload files in the browser and send a link. Anyone with the link can download them without an account.

- Links to one or more files, downloaded one by one or as a ZIP
- Password and expiry date for each link, both optional
- Title, password, expiry date, limits and the files of a link can be changed later, the address of the link stays the same
- Upload links through which others can send you files, optionally with a password, an expiry date, a maximum file size and a maximum number of files
- Start page with the files you explicitly publish, sorted into folders and searchable
- Large files: an upload continues by itself after the connection drops
- The admin can download every file, or several as a ZIP, and delete several at once
- The admin page shows new files at once, without reloading
- Light and dark mode, also on the phone
- Interface in English or German, depending on the browser's language, with a switch on every page
- Files are stored under their normal names in a folder of your choice

## Getting started

You need [Docker](https://docs.docker.com/get-started/get-docker/) with Compose. Docker Desktop includes both.

1. Download the repository and change into its folder.
2. Copy `.env.example` to `.env`.
3. Set at least these two values in `.env`:

   ```ini
   ADMIN_PASSWORD='a long password of your own'

   # Windows
   UPLOAD_PATH='D:\Shares'
   # or Linux
   UPLOAD_PATH='/srv/eagleshare'
   ```

4. Start it:

   ```sh
   docker compose up -d --build
   ```

The start page is at <http://localhost:28200>, the admin page at <http://localhost:28200/admin>.

After changing `.env`, run `docker compose up -d`. To update, run `git pull` and then `docker compose up -d --build`.

## Running it with Portainer

Portainer fetches the code from this repository and builds the image itself. You don't need the `.env` file for this. Tested with Portainer CE 2.45.

1. Open **Stacks > Add stack**, enter `eagleshare` as the name and choose **Repository**.
2. Enter `https://github.com/eaglechlapf/eagleshare` as the repository. Newer versions do this through **Create new source**.
3. **Repository reference**: `refs/heads/main`
4. **Compose path**: `docker-compose.yml` (already filled in)
5. Under **Environment variables**, add at least `ADMIN_PASSWORD` and `UPLOAD_PATH`, without quotes. The others are listed under [Settings](#settings).
6. Choose **Deploy the stack**. The first start takes a little longer because the image is built.

Things to know:

- `UPLOAD_PATH` must be a full path on the Docker host, for example `/srv/eagleshare`. A path like `./uploads` would be looked up inside the Portainer container.
- On Windows with Docker Desktop, try `D:\Shares` first. If Portainer reports an invalid path, use `/run/desktop/mnt/host/d/Shares`.
- Write a `$` in the password as `$$`, otherwise it arrives changed.
- The container `eagleshare-init-1` ends up as "exited - code 0". That is correct, it is only needed at startup. Its log ends with "Setup successful".

To update, open the stack and choose **Pull and redeploy**. Your files and links are kept.

## Receiving files

Under **Upload links** on the admin page you create a link through which others can send you files without an account. All settings are optional:

- **Title**. Visitors see it even before they enter the password. The files that arrive go into a folder with this name on the admin page. Without a title they get no folder.
- **Password** and **expiry date**, as with download links. An upload that started in time may still finish after the link has expired.
- **Size per file**. `MAX_FILE_SIZE` applies in addition.
- **Number of files** that may arrive through this link in total. Deleting a file does not make room for another one. Without a number, a link accepts 1000 files.

Only you see the files that arrive, together with the link they came through. Visitors see neither the files of others nor their own from earlier visits. Nothing is shared until you publish a file or create a download link for it. When you delete an upload link, the files stay.

EagleShare does not scan files for viruses. Check files from strangers before you open them.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `ADMIN_PASSWORD` | – | Password for the admin page, at least 12 characters. Required. |
| `UPLOAD_PATH` | `./uploads` | Folder on the host for the files, as a Windows or Linux path. |
| `PORT` | `28200` | Port on the host. |
| `BIND_ADDRESS` | `0.0.0.0` | Address the port is opened on. `127.0.0.1` means: only on this machine. |
| `BASE_URL` | empty | Public address used in links, e.g. `https://files.example.com`. |
| `MAX_FILE_SIZE` | empty | Largest file allowed, e.g. `500MB` or `2GB`. Empty means no limit other than the free disk space. |
| `NETWORK` | `eagleshare` | Name of the Docker network. |
| `NETWORK_EXTERNAL` | `false` | `true` if the network already exists, such as the one of your reverse proxy. |
| `TRUST_PROXY` | `false` | `true` if EagleShare can only be reached through a reverse proxy. |
| `PUID`, `PGID` | `1000` | Linux only: user and group that own the files. |
| `TZ` | `Europe/Berlin` | Time zone for the expiry dates shown to recipients. |

On Linux, the user `PUID` must be allowed to write to the upload folder. EagleShare hands over a folder that Docker has just created by itself. For a folder that already has content, run `sudo chown 1000:1000 /srv/eagleshare`.

## Exposing it to the internet

Without HTTPS, passwords and files travel unencrypted. Put a reverse proxy that handles HTTPS in front of EagleShare, and don't open port 28200 to the outside yourself. On Linux, ports opened by Docker also bypass firewalls such as `ufw`.

```ini
BASE_URL=https://files.example.com
BIND_ADDRESS=127.0.0.1
TRUST_PROXY=true
```

Only combine `TRUST_PROXY=true` with `BIND_ADDRESS=127.0.0.1`. If the port can also be reached directly, attackers can fake their address and get around the password lockout. Open the admin page at its https address from then on, because the browser does not keep the sign-in over http.

If the proxy itself runs in Docker, enter its network as `NETWORK` and set `NETWORK_EXTERNAL=true`. The target is then `http://eagleshare:28200`, otherwise `http://127.0.0.1:28200`.

Example for [Caddy](https://caddyserver.com), which takes care of the certificate itself:

```
files.example.com {
	reverse_proxy 127.0.0.1:28200
}
```

With nginx, three lines matter. Without them it refuses uploads over 1 MB and all visitors look the same:

```nginx
location / {
    proxy_pass http://127.0.0.1:28200;
    client_max_body_size 16m;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

## Security

- The container runs without root, without Linux capabilities and with a read-only file system. The image contains only the program, no shell and no other packages.
- The `init` service runs briefly before each start. It may only change owners, has no network, and hands newly created folders over to the unprivileged user.
- After 10 wrong passwords, sign-in is blocked for 5 minutes. A browser that has signed in before is not locked out by other people's failed attempts.
- With Docker Desktop (Windows, macOS), and behind a proxy without `TRUST_PROXY`, EagleShare usually sees all visitors under the same address. The lockout then applies to everyone together: failed attempts by strangers can lock out a new browser, or the recipients of a password-protected link, for 5 minutes.
- A public address can hold at most 100 connections at a time. Behind a proxy, the proxy has to limit connections per visitor.
- Uploads through upload links always leave at least 1 GB of the disk free. Without a size and number limit, anyone with the link can otherwise fill the disk, so set limits for links that many people know. If the disk does not report its free space, upload links only work with both limits.
- Shortcuts and similar files that Windows evaluates as soon as you open their folder (such as `.lnk`, `.url`, `desktop.ini`) are stored and downloaded with the ending `.blocked` if they come through an upload link.
- A download that started before the link expired may still finish. If you delete the link or change its password, a running ZIP download stops at the next file.
- Link passwords are only stored as a hash (PBKDF2). Links contain 128 bits of randomness and cannot be guessed.
- The admin password is stored in plain text in `.env`, so protect that file. Alternatively, EagleShare reads it from the file named in `ADMIN_PASSWORD_FILE`.

## Backup

A backup consists of the `UPLOAD_PATH` folder and the Docker volume `eagleshare_config` (in Portainer: the name of the stack plus `_config`), which holds the links and settings. `docker compose down -v` deletes this volume and with it all links.

## Development

```sh
go test ./...
```

The program only uses Go's standard library. The interface is in `web/` and needs no build step.

The English texts are written directly in the code, the translations are in `web/i18n/`. To add a language, create a file there and add its code to `languages` and `languageNames` in `i18n.go`. `go test` reports missing texts.

Every pull request and every push to `main` runs the tests and is checked for known vulnerabilities with [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck), using the Go version from the Dockerfile.
