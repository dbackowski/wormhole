# Wormhole 🕳️

[![Tests](https://github.com/dbackowski/wormhole/actions/workflows/test.yml/badge.svg)](https://github.com/dbackowski/wormhole/actions/workflows/test.yml)

A simple HTTP tunneling tool that exposes your local development server to the internet through custom subdomains.

![Wormhole CLI](docs/cli.png)

## What it does

Wormhole creates a tunnel between your local development server and the internet, allowing you to:

- Share your local web application with others instantly
- Test webhooks and APIs that require public URLs
- Demo your work-in-progress applications
- Access your local development environment from anywhere
- Point a mobile app at your local API

**Contents:** [Quick Start](#quick-start) · [Installation](#installation) · [Usage](#usage) · [Features](#features) · [Web UI](#web-ui) · [Authentication](#authentication) · [How it works](#how-it-works) · [Server Endpoints](#server-endpoints) · [Self-Hosting](#self-hosting) · [Limitations](#limitations) · [Requirements](#requirements) · [License](#license) · [Contributing](#contributing)

## Quick Start

This needs Go 1.26 or later, and runs a server on your own machine.

### 1. Start the server
```bash
go run cmd/server/main.go
```

### 2. Connect your local app
```bash
go run cmd/client/main.go -server=http://localhost:8080 -domain=myapp -local=http://localhost:3000
```

If the client fails with `lookup myapp.localhost ...: no such host`, your system does not resolve subdomains of `localhost` (common on Linux without systemd-resolved, and in containers). `/etc/hosts` takes no wildcards, so use a fixed `-domain` and add that name:

```bash
echo '127.0.0.1 myapp.localhost' | sudo tee -a /etc/hosts
```

### 3. Access your app
Your local server is now available at: `http://myapp.localhost:8080`

## Installation

The client's default server, `wormhole.tools`, is private: only Google accounts on its allowlist can log in. Run your own (see [Quick Start](#quick-start) or [Self-Hosting](#self-hosting)) and point the client at it with `-server`.

### Download Pre-built Binaries

Download the latest release for your platform from the [Releases](https://github.com/dbackowski/wormhole/releases) page. Pre-built binaries are provided for Linux and macOS (amd64 and arm64). Archives are named `wormhole-<client|server>-<linux|darwin>-<amd64|arm64>.tar.gz`; the client archive contains `wormhole`, the server archive `wormhole-server`.

To check a download, get `checksums.txt` from the same release and run, in the folder holding both:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
```

On Linux, `sha256sum -c checksums.txt --ignore-missing` does the same.

**Other platforms:** The client also builds from source on FreeBSD, OpenBSD, NetBSD and DragonFly BSD. Windows is not supported natively; run the Linux binary under [WSL](https://learn.microsoft.com/windows/wsl/) instead. The server builds on any platform Go supports.

**Linux:**
```bash
tar -xzf wormhole-client-linux-amd64.tar.gz
./wormhole -server=https://yourdomain.com -domain=myapp -local=http://localhost:3000
```

**macOS:**

The binaries are not signed with an Apple Developer certificate, so macOS blocks a copy downloaded with a browser. Clear the quarantine flag after extracting (`xattr -c` removes all extended attributes, and does nothing on a file downloaded with `curl`, which has none):

```bash
tar -xzf wormhole-client-darwin-arm64.tar.gz
xattr -c wormhole
./wormhole -server=https://yourdomain.com -domain=myapp -local=http://localhost:3000
```

To run `wormhole` from anywhere, move it onto your `PATH`, e.g. `sudo mv wormhole /usr/local/bin/`.

### Build from Source

```bash
git clone https://github.com/dbackowski/wormhole.git
cd wormhole
make build
```

This produces `bin/client/wormhole` and `bin/server/wormhole-server`.

To install the client to `/usr/local/bin` so `wormhole` works from anywhere:

```bash
make build
sudo make install
```

Pass `PREFIX` to install elsewhere, e.g. `make install PREFIX=$HOME/.local`. Remove it with `sudo make uninstall`.

To run the test suite:

```bash
make test
```

## Usage

### Server Options
```bash
go run cmd/server/main.go -port=8080
```

**Optional flags:**
- `-port`: Port to run the server on (default: 8080)
- `-host`: Public hostname of this server, bare: `wormhole.tools`, not `https://wormhole.tools` or `wormhole.tools:443`, which the server refuses. Requests to `<name>.<host>` are tunneled; `/health` and `/admin` are served on the host itself (and on an IP or `localhost`, for health probes); any other `Host` gets `400`. **Required on a real domain**: without it, every `Host` with a dot is taken for a tunnel, so your apex answers `502` instead of serving `/admin`. Leave it unset for local development on `*.localhost`
- `-no-login`: Let a server with `-host` run without Google login, so that anyone can open tunnels on your domain. Without it, a server with `-host` refuses to start unless `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are set, so missing secrets cannot leave it open by accident
- `-db`: SQLite database holding the allowlist and client tokens (default: `wormhole.db` in the working directory; the Docker image uses `/data/wormhole.db`). Only used when login is enabled, see [Authentication](#authentication)
- `-debug`: Enable debug logging. Each request adds its header names, never header values or bodies; query strings are left out at every level
- `-version`: Print version and exit

**Environment variables:**
- `WORMHOLE_HOST`: Same as `-host`; the flag takes precedence
- `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`: Enable Google login, see [Authentication](#authentication). Read from the environment only, to keep the secret off the command line

### Client Options
```bash
go run cmd/client/main.go -server=http://localhost:8080 -domain=mysubdomain -local=http://localhost:3000
```

**Required flags:**
- `-local`: URL of your local development server. For an `https` URL, this machine must trust the certificate: with a self-signed one, every request answers `502`. Use your app's `http` port if it has one, or a certificate from [mkcert](https://github.com/FiloSottile/mkcert)

**Optional flags:**
- `-domain`: Your unique subdomain name: lowercase letters, digits and hyphens, up to 63 characters, no dots. When omitted, the client picks a random 8-character one (e.g. `k3x9q2ma`), shown in the terminal and the Web UI; it stays the same across reconnects but changes on every run
- `-server`: Server URL (default: `https://wormhole.tools`, which is private, see [Installation](#installation)). Use a hostname, not an IP address: the client connects to `<domain>.<server host>`, so `-server=http://192.168.1.5:8080` would dial `myapp.192.168.1.5`, which never resolves
- `-auth-token`: Client token to connect with, instead of logging in through the browser (for scripts and CI). A rejected token makes the client exit rather than start a login. A token unused for 30 days expires, so a job that runs less often needs a fresh one each time. Other users on the machine can read the command line, so prefer `WORMHOLE_AUTH_TOKEN`
- `-webui-port`: Port for the Web UI dashboard (default: 4040). Each client running on the same machine needs its own; if the port is taken, the client exits
- `-version`: Print version and exit

**Environment variables:**
- `WORMHOLE_AUTH_TOKEN`: Same as `-auth-token`, kept out of the process list; the flag takes precedence. Even set but empty, it rules out a browser login, so a CI job whose secret is missing fails at once. Set it per job or service, not in your shell profile: like the flag, it goes to whatever `-server` you pass

`~/.wormhole/config` holds only the tokens saved by logging in (see [Authentication](#authentication)); everything else comes from the flags above.

## Features

✅ **Custom Subdomains** - Choose your own subdomain name, or get a random one  
✅ **Real-time Tunneling** - Instant request forwarding via WebSockets  
✅ **Streaming** - Request and response bodies stream through the tunnel with no size limit, so large uploads and downloads work, and Server-Sent Events reach the browser as your app writes them  
✅ **WebSocket Passthrough** - WebSockets your app serves work through the tunnel, with their messages shown in the Web UI  
✅ **Header Forwarding** - End-to-end headers are forwarded; hop-by-hop headers are stripped, `Host` is set to the tunnel host, and `X-Forwarded-For`/`-Proto`/`-Host` are added so your local app sees the original client IP and public URL (standard proxy behavior)  
✅ **Multiple Clients** - Support for multiple simultaneous tunnels  
✅ **Automatic Cleanup** - Domains are released when clients disconnect  
✅ **Automatic Reconnect** - The client retries with exponential backoff if the connection drops  
✅ **Live Terminal View** - The client lists recent requests in the terminal, as many as fit the window; press `q` to quit, `c` to clear. Without a terminal (CI, a service manager, output redirected to a file) it prints a plain line per finished request and per connection change instead  
✅ **Web UI Dashboard** - Monitor tunneled requests in a browser at `http://localhost:4040`  
✅ **Google Login** - Only emails on an allowlist you manage at `/admin` can open tunnels  

## Web UI

When the client is running, a dashboard is available at `http://localhost:4040` where you can:

- See the active tunnel URL
- View recent requests with method, path, status code, duration (how long your local app took to respond, plus the total when sending the body took at least a second longer, as in `58 ms / 6.3 s`; the terminal view shows the same), and timestamp
- Inspect request/response headers and bodies
- See query parameters and form-encoded request bodies (`application/x-www-form-urlencoded`) decoded as name/value pairs, with the raw body still shown
- For WebSockets: see whether each socket is open, the bytes and message counts in each direction, and its recent messages (text, JSON, binary as hex, close codes)
- Send a request to your local app again with the **Replay** button, say a webhook you are debugging, without triggering it at its source. It also works for a request that came while your app was down. The replay goes straight from the client to your app, never through the server, and shows in the list as a new request marked `replay`. Requests whose body was not stored whole (it is over 64 KB, or your app answered without reading all of it) and WebSocket handshakes cannot be replayed. Webhook signatures that cover a timestamp, like Stripe's, fail verification once the event is older than the sender's tolerance (5 minutes for Stripe)
- Copy a request as a `curl` command with **Copy as curl**, to edit it, script it, or run it while watching your app. The command targets your local app with the request's original headers, `Host` and `X-Forwarded-*` included, so your app gets what it got the first time. It carries any cookies, tokens and signatures the request had, so check it before pasting it somewhere public. Requests with a binary body or one not stored whole, and WebSocket handshakes, cannot be copied
- Filter the list by method, path or status as you type; `4xx` or `5xx` matches a status class, and `websocket`, `replay` and `error` (forwarding failed) match those requests
- Freeze the list with the **Pause** button when requests arrive faster than you can click them; **Resume** catches up
- Keep reading a selected request under busy traffic: its details stay open after it has left the history
- Clear the request history with the **Clear** button (also clears the terminal view)

![Dashboard with request list](docs/dashboard.png)

To use a different port:
```bash
go run cmd/client/main.go -server=http://localhost:8080 -domain=myapp -local=http://localhost:3000 -webui-port=5050
```

## Authentication

When `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are set, clients must log in with Google, and only emails on the server's allowlist get in. Without them, login is disabled and any client can connect, which suits local development. A server with `-host` set refuses to start without them unless you pass `-no-login`: an open server on a public domain is soon found and used to host phishing pages under your name.

### Setting up Google login

1. In the [Google Cloud Console](https://console.cloud.google.com/apis/credentials), create an OAuth client of type **Web application** with the redirect URI `https://yourdomain.com/auth/callback` (for local testing also `http://localhost:8080/auth/callback`). Publish the consent screen; the `openid` and `email` scopes need no verification.
2. Start the server with the client ID and secret in the environment (see [Docker](#docker) and [Fly.io](#flyio)).
3. On first start the database has no admin, and the server logs a one-time setup link:
   ```
   level=WARN msg="No admin yet. Open this link and log in with Google to become the admin" url="https://yourdomain.com/admin/setup?code=..."
   ```
   Open it and log in with Google: that account becomes the admin. A restart before then logs a new link, and the old one stops working.
4. Manage the allowlist at `https://yourdomain.com/admin`: add or remove emails and make other users admins. There is always at least one admin. Admins are on the allowlist too.

The admin page also shows the server's state: active tunnels with their owner, client IP and request counts, open WebSockets, who is online, and requests and errors since the server started. A client that loses its connection and reconnects keeps its tunnel's connect time and request count, and the page shows how many times it reconnected. These numbers live in memory, so a restart or deploy resets them.

![Admin dashboard with active tunnels and users](docs/admin.png)

Removing a user revokes their client tokens and closes their open tunnels at once. Their client's reconnect is then refused, and it exits.

The **Client tokens** section lists every token in use, one per client login, with when it was issued and last used. **Revoke** one, say of a lost laptop, to shut that machine out without removing its user, who would lose their reserved domains with it. Revoking closes the user's tunnels; those on their other machines reconnect with their own tokens.

### Reserved domains

By default anyone on the allowlist can use any free subdomain. In the admin page's **Reserved domains** section you can reserve one for a user, say `damian` for `damian@example.com`: from then on only that user can open a tunnel on `damian.yourdomain.com`. Anyone else is refused with `403`, and their client exits with:

```
Domain "damian" is reserved for another user. Please choose another one with -domain.
```

Reserving a domain that someone else is using closes their tunnel at once. Admins are bound by reservations too; to hand a domain to someone else, release it and reserve it again. Removing a user releases their domains.

### Logging in from the client

The first time you run the client against a server with login enabled, it opens your browser to log in with Google:

```
$ wormhole -domain=myapp -local=http://localhost:3000
Log in to wormhole.tools in your browser. If it does not open, visit:

  https://wormhole.tools/cli/login?...

Logged in as you@gmail.com.
```

If your email is on the allowlist, the client saves its token to `~/.wormhole/config` (as `AUTH_TOKEN@https://wormhole.tools=...`, readable only by you) and connects. Later runs use the saved token. When the server rejects it, for example after an admin removed you and added you back, the client logs in again.

Each login gets its own token, so logging in on a second machine does not log out the first. A token unused for 30 days expires, and the client then logs in again; a tunnel that stays connected counts as use. Deleting the server's `AUTH_TOKEN@...` line logs this machine out, but the token stays valid on the server until it expires: if it may have leaked, ask an admin to revoke it.

The config file holds one token per server, and the client sends a token only to the server that issued it, over the same scheme (`http` or `https`). It warns before sending one over plain `http` to another machine, where anyone on the network path can read it. A token given with `-auth-token` or `WORMHOLE_AUTH_TOKEN` goes to whatever `-server` you pass.

Clients up to `v1.0.10` saved a single `AUTH_TOKEN=...` line that does not name its server. It is no longer used, and the next login removes it: log in again or, on a machine without a browser, rename it to `AUTH_TOKEN@https://yourdomain.com=...` for the server it came from.

The browser is sent back to a temporary listener on `127.0.0.1`, so it must run on the same machine as the client. On a machine you reach over SSH, log in on your own computer and copy `~/.wormhole/config` over, or pass the token in `WORMHOLE_AUTH_TOKEN`.

## How it works

```mermaid
graph TD
    A[Browser] -->|HTTP Request| B[Wormhole Server<br>myapp.server:8080]
    B -->|WebSocket| C[Wormhole Client]
    C -->|HTTP| D[Local Dev Server<br>localhost:3000]
    D -->|Response| C
    C -->|WebSocket| B
    B -->|HTTP Response| A
```

1. The server listens for client connections and HTTP requests
2. Clients connect via WebSocket and claim a subdomain
3. HTTP requests to `subdomain.server:port` are forwarded to the client over WebSocket
4. The client forwards requests to your local server and returns responses. Bodies in both directions travel in 32 KB chunks as they arrive, so neither side holds a whole body in memory
5. A WebSocket handshake is forwarded the same way. Once your local server accepts it, the raw connection is relayed in both directions over the same tunnel until either side closes it

## Server Endpoints

| Endpoint | Description |
|----------|-------------|
| `/health` | Health check, returns `OK`. Served on the server's own host only |
| `/admin` | Admin panel: active tunnels, server stats, and the allowlist. Served on the server's own host only, when login is enabled |
| `/cli/login`, `/cli/token`, `/auth/callback`, `/admin/*` | Google login for the client and the admin panel |
| `/*` | Everything else is tunneled to the matching subdomain client |

Client connections are not a path. The server recognizes them as WebSocket upgrades carrying the `X-Wormhole-Client` header, at whatever path the client dialed, so no path is reserved on your tunnel.

### Status codes

Statuses the server returns for tunneled requests, rather than passing through from your local app:

| Status | Meaning |
|--------|---------|
| `400 Bad Request` | The `Host` is not `<name>.<host>` for the server's `-host`, such as a foreign domain or a nested subdomain; or the request body stalled for 30 seconds or broke off mid-upload |
| `502 Bad Gateway` | No client is connected for the subdomain, the tunnel dropped mid-request, or the local server was unreachable or sent no response headers within 30 seconds |
| `503 Service Unavailable` | The tunnel is already carrying 64 concurrent requests, or already has 100 open WebSockets |
| `504 Gateway Timeout` | No response headers from the client within 35 seconds of the request body arriving |

## Self-Hosting

To run your own Wormhole server, you need:

1. **Wildcard DNS** - Point `*.yourdomain.com` to your server so that subdomain-based routing works
2. **TLS termination** - Wormhole does not handle TLS natively. Use a reverse proxy like Caddy or nginx to terminate TLS. It needs a certificate for `*.yourdomain.com` as well as `yourdomain.com`, and Let's Encrypt issues wildcard certificates only through a DNS challenge, so the proxy needs API access to your DNS provider
3. **Run the server** with `-host` set to your public hostname (see [Server Options](#server-options)) and Google login set up (see [Authentication](#setting-up-google-login)):
   ```bash
   GOOGLE_CLIENT_ID=... GOOGLE_CLIENT_SECRET=... ./wormhole-server -port=8080 -host=yourdomain.com
   ```

For example with Caddy and Cloudflare DNS. The DNS challenge needs a Caddy built with its DNS module: `xcaddy build --with github.com/caddy-dns/cloudflare`.

```
yourdomain.com, *.yourdomain.com {
	tls {
		dns cloudflare {env.CLOUDFLARE_API_TOKEN}
	}
	reverse_proxy localhost:8080 {
		# Pass streamed responses, such as Server-Sent Events, on at once.
		flush_interval -1
	}
}
```

Caddy forwards WebSockets and sets `X-Forwarded-For`, `-Proto` and `-Host` itself. nginx needs more of it spelled out: the original `Host` (the server routes on it), the WebSocket headers, no buffering (by default nginx holds whole bodies, which delays streamed responses and uploads) and no body size cap:

```nginx
map $http_upgrade $connection_upgrade {
	default upgrade;
	''      close;
}

server {
	listen 443 ssl;
	server_name yourdomain.com *.yourdomain.com;
	# ssl_certificate and ssl_certificate_key: a certificate covering both names

	location / {
		proxy_pass http://127.0.0.1:8080;
		proxy_http_version 1.1;
		proxy_set_header Host $host;
		proxy_set_header Upgrade $http_upgrade;
		proxy_set_header Connection $connection_upgrade;
		proxy_set_header X-Forwarded-For $remote_addr;
		proxy_set_header X-Forwarded-Proto $scheme;
		proxy_buffering off;
		proxy_request_buffering off;
		client_max_body_size 0;
		# Idle event streams and WebSockets would otherwise be cut after 60 s.
		proxy_read_timeout 1h;
	}
}
```

> **Shared servers and cookies:** All tunnels on your server are subdomains of one domain, so unless that domain is on the [Public Suffix List](https://publicsuffix.org/), browsers treat them as one site. Any tunnel can then set cookies (via `Set-Cookie` or JavaScript) that every other tunnel receives, enabling session fixation and CSRF-token overwrites, and `SameSite` does not separate them. This does not matter if only you or your team use the server. If untrusted users share it, [submit your domain to the list](https://github.com/publicsuffix/list/wiki/Guidelines) (private section).

> **Forwarded headers behind TLS termination:** The server adds `X-Forwarded-Proto` to each tunneled request. Because TLS is terminated by your reverse proxy, an inbound `X-Forwarded-Proto` (set by Caddy/nginx) is always honored; when absent, the value defaults to `https` if `-host` is set and `http` otherwise. `X-Forwarded-For` appends the incoming peer to any existing chain, so configure your proxy to forward the real client IP.

### Docker

```bash
docker build -t wormhole .
docker run -p 8080:8080 -v wormhole-data:/data -e WORMHOLE_HOST=yourdomain.com \
  -e GOOGLE_CLIENT_ID=... -e GOOGLE_CLIENT_SECRET=... wormhole
```

### Fly.io

The repository includes a `fly.toml` for deployment to Fly.io. It is the configuration of `wormhole.tools`, so first change `app` to a name of your own and `WORMHOLE_HOST` to your domain. Then:

```bash
fly apps create your-app-name
fly volumes create wormhole_data --region fra --size 1   # same region as primary_region
fly secrets set GOOGLE_CLIENT_ID=... GOOGLE_CLIENT_SECRET=...
fly deploy
```

The database is SQLite on that volume, so the app must run on a single machine.

Fly terminates TLS, but it needs a certificate for each name the server answers on:

```bash
fly certs add yourdomain.com
fly certs add "*.yourdomain.com"
```

Point `yourdomain.com` and `*.yourdomain.com` at the addresses `fly ips list` shows. The wildcard certificate is validated through DNS: add the `_acme-challenge` record that `fly certs show "*.yourdomain.com"` lists. Once deployed, `fly logs` shows the one-time admin setup link (see [Authentication](#setting-up-google-login)).

For automatic deploys on push to main, set `FLY_API_TOKEN` as a GitHub secret.

## Limitations

- **WebSockets are uncompressed** - The client removes `Sec-WebSocket-Extensions` from the handshake so that `permessage-deflate` is never negotiated, which lets the Web UI read the messages. Your app sees no compression offered
- **100 open WebSockets per tunnel** - Beyond that the server returns `503 Service Unavailable`
- **Throughput per request is bounded by the window** - Each body and WebSocket may have 256 KB in flight before the receiving side acknowledges it, so one transfer moves at most 256 KB per round trip to the server, about 8 MB/s at 30 ms. A slow reader slows only its own transfer, never the rest of the tunnel
- **WebSockets end when the tunnel drops** - If the client loses its connection to the server, its open sockets are closed; your app's own reconnect logic takes over from there
- **No built-in TLS** - Requires a reverse proxy for HTTPS
- **30 second response header timeout** - Your local server has 30 seconds from receiving the whole request body to send its response headers, or the client returns `502 Bad Gateway`; the server independently stops waiting after 35 seconds and returns `504 Gateway Timeout`. The body itself has no time limit, so a long download or an event stream runs as long as it needs. An upload that stalls for 30 seconds is cut off with `400 Bad Request`
- **Stalled downloads are cut off after 60 seconds** - A visitor who stops reading for that long, say with a large video paused, gets an incomplete response. Slow but steady downloads are fine, and so are event streams with nothing to send
- **No HTTP trailers, so no gRPC** - Trailers your app sends after a response body are dropped, and gRPC reports its status in them
- **64 concurrent requests per tunnel** - Beyond that the tunnel returns `503 Service Unavailable` until a slot frees up. A request holds its slot until its response body has been sent, so each open Server-Sent Events connection takes one. Requests reach your local app as soon as their headers arrive, so a burst opens as many connections to it at once; a server with a tiny connection queue (Python's `http.server` queues 5) may refuse some
- **Request history keeps the last 500 requests** - Older ones drop out of the terminal view and the Web UI. Each stored body is cut to its first 64 KB; the Web UI says when one was truncated. Your app always receives the full body
- **Redirects are passed through unchanged** - The client neither follows redirects from your local server nor rewrites their `Location`. Your app receives the tunnel's `Host`, so redirects built from it stay on the tunnel, but one hard-coded to `http://localhost:3000` takes the browser off it. Behind https, an app that ignores `X-Forwarded-Proto` builds `http://` URLs. Use relative redirects, or build absolute URLs from `Host` and `X-Forwarded-Proto`
- **Reconnect is time-limited** - If the connection drops, the client retries with exponential backoff (500 ms up to 30 s) for 5 minutes, then exits with status 1, so a supervisor such as systemd `Restart=on-failure` can restart it. If the server rejects the token (say an admin removed you), the client stops retrying immediately; run it again to log in. It also stops at once if an admin reserved its domain for another user; run it again with another `-domain`. Requests in flight when the connection drops fail with `502 Bad Gateway`, or are cut off if their response had started

## Requirements

- Go 1.26 or later, to build from source or use `go run`. The pre-built binaries need nothing else
- A client and server from the same release. Client and server check each other's protocol version when the client connects: since bodies are streamed, the server refuses clients up to `v1.0.9` with `426 Upgrade Required`, and a current client refuses a server up to `v1.0.9`. Upgrade both together
- Available port for the server (default: 8080)
- Local development server to tunnel

## License

Released under the [MIT License](MIT-LICENSE.txt).

## Contributing

Feel free to open issues and submit pull requests to improve Wormhole!
