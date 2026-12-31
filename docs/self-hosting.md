# Self-Hosting

To run your own Wormhole server, you need:

1. **Wildcard DNS** - Point `*.yourdomain.com` to your server so that subdomain-based routing works
2. **TLS termination** - Wormhole does not handle TLS natively. Use a reverse proxy like Caddy or nginx to terminate TLS. It needs a certificate for `*.yourdomain.com` as well as `yourdomain.com`, and Let's Encrypt issues wildcard certificates only through a DNS challenge, so the proxy needs API access to your DNS provider
3. **Run the server** with `-host` set to your public hostname (see [Server Options](../README.md#server-options)) and Google login set up (see [Authentication](authentication.md#setting-up-google-login)):
   ```bash
   GOOGLE_CLIENT_ID=... GOOGLE_CLIENT_SECRET=... ./wormhole-server -port=8080 -host=yourdomain.com
   ```
   The server listens on all interfaces, so close its port to the internet with a firewall. Otherwise anyone could reach it over plain HTTP, past the proxy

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

## Docker

```bash
docker build -t wormhole .
docker run -p 127.0.0.1:8080:8080 -v wormhole-data:/data -e WORMHOLE_HOST=yourdomain.com \
  -e GOOGLE_CLIENT_ID=... -e GOOGLE_CLIENT_SECRET=... wormhole
```

This publishes the port on `127.0.0.1` only, for a reverse proxy on the same machine. With `-p 8080:8080`, anyone could reach the server over plain HTTP, past the proxy. If the proxy runs elsewhere, publish the port on a private address it can reach.

## Fly.io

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

Point `yourdomain.com` and `*.yourdomain.com` at the addresses `fly ips list` shows. The wildcard certificate is validated through DNS: add the `_acme-challenge` record that `fly certs show "*.yourdomain.com"` lists. Once deployed, `fly logs` shows the one-time admin setup link (see [Authentication](authentication.md#setting-up-google-login)).

For automatic deploys on push to main, set `FLY_API_TOKEN` as a GitHub secret.

## Backups

The database (`-db`, `/data/wormhole.db` in Docker) holds the allowlist, the client tokens and the reserved domains. Without it the server starts over: it logs a new admin setup link, and every user has to be added and log in again. The tokens are stored only as hashes, but the file lists your users' emails, so keep copies private.

Copy it with SQLite's own backup command, which is safe while the server runs:

```bash
sqlite3 wormhole.db ".backup wormhole-backup.db"
```

The Docker image has no shell or `sqlite3`, so with the volume from [Docker](#docker) above, use another container:

```bash
docker run --rm -v wormhole-data:/data -v "$PWD":/backup alpine \
  sh -c 'apk add -q sqlite && sqlite3 /data/wormhole.db ".backup /backup/wormhole-backup.db"'
```

Fly.io takes a snapshot of each volume daily and keeps it for 5 days by default; `fly volumes list` and `fly volumes snapshots list <volume id>` show them.

To restore, stop the server and put the copy in place of the database.
