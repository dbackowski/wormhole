# Authentication

When `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are set, clients must log in with Google, and only emails on the server's allowlist get in. Without them, login is disabled and any client can connect, which suits local development. A server with `-host` set refuses to start without them unless you pass `-no-login`: an open server on a public domain is soon found and used to host phishing pages under your name.

## Setting up Google login

1. In the [Google Cloud Console](https://console.cloud.google.com/apis/credentials), create an OAuth client of type **Web application** with the redirect URI `https://yourdomain.com/auth/callback` (for local testing also `http://localhost:8080/auth/callback`). Publish the consent screen; the `openid` and `email` scopes need no verification.
2. Start the server with the client ID and secret in the environment (see [Docker](self-hosting.md#docker) and [Fly.io](self-hosting.md#flyio)).
3. On first start the database has no admin, and the server logs a one-time setup link:
   ```
   level=WARN msg="No admin yet. Open this link and log in with Google to become the admin" url="https://yourdomain.com/admin/setup?code=..."
   ```
   Open it and log in with Google: that account becomes the admin. A restart before then logs a new link, and the old one stops working.
4. Manage the allowlist at `https://yourdomain.com/admin`: add or remove emails and make other users admins. There is always at least one admin. Admins are on the allowlist too.

The admin page also shows the server's state: active tunnels with their owner, client IP and request counts, open WebSockets, who is online, and requests and errors since the server started. A client that loses its connection and reconnects keeps its tunnel's connect time and request count, and the page shows how many times it reconnected. These numbers live in memory, so a restart or deploy resets them.

![Admin dashboard with active tunnels and users](admin.png)

Removing a user revokes their client tokens and closes their open tunnels at once. Their client's reconnect is then refused, and it exits.

The **Client tokens** section lists every token in use, one per client login, with when it was issued and last used. **Revoke** one, say of a lost laptop, to shut that machine out without removing its user, who would lose their reserved domains with it. Revoking closes the user's tunnels; those on their other machines reconnect with their own tokens.

## Reserved domains

By default anyone on the allowlist can use any free subdomain. In the admin page's **Reserved domains** section you can reserve one for a user, say `damian` for `damian@example.com`: from then on only that user can open a tunnel on `damian.yourdomain.com`. Anyone else is refused with `403`, and their client exits with:

```
Domain "damian" is reserved for another user. Please choose another one with -domain.
```

Reserving a domain that someone else is using closes their tunnel at once. Admins are bound by reservations too; to hand a domain to someone else, release it and reserve it again. Removing a user releases their domains.

## Logging in from the client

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
