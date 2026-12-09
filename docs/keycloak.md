# Keycloak

Keycloak 26.8.2 runs in Docker and is the only place passwords live. Petty stores the Keycloak subject (`sub`) on each user's photos and linked storage accounts. Login is required: with no client configured, `/auth/login` returns 503.

## Realms

| Realm    | What it is                                                                                                                                                                                                                               |
| -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `master` | The admin console at <http://localhost:8180/admin>. `make keycloak-setup` relies on the temporary admin Keycloak creates on first start (`admin` / `admin` in dev). Replace that user; the bootstrap password stops working once you do. |
| `petty`  | Users, registration, and the app client. The issuer is `http://localhost:8180/realms/petty`.                                                                                                                                             |

Browser URLs, registered on the client:

- Valid redirect URI: `http://localhost:5173/auth/callback`
- Valid post logout redirect URI: `http://localhost:5173/`
- Web origins: `http://localhost:5173`

Those are followed by the browser, so `localhost` is your machine. Keycloak does not connect to them.

## Login

1. **Log in** goes to `/auth/login`. Vite proxies `/auth` to Go (`:8787`).
2. Go redirects the browser to Keycloak (authorization code, PKCE, scopes `openid profile email`).
3. Keycloak sends the browser to `/auth/callback`. Go exchanges the code and checks the id token.
4. Go sets an HttpOnly cookie named `session`, signed with `STATE_SIGNING_KEY`. It holds `sub`, the Keycloak session id (`sid`), email, and name. Default lifetime is 30 days (`SESSION_TTL`, `720h`).
5. Go inserts one `login_sessions` row: that `sid`, the `sub`, and the same expiry as the cookie. One user can have many rows, one per browser. The worker reaper deletes rows once that expiry has passed. A cookie past its signature expiry is already rejected.

Keycloak access and refresh tokens are discarded. Each later `/api` request checks the cookie signature, then checks that the `sid` row is still there. A missing or bad cookie is 401.

## Logout

The profile **Log out** button is `GET /auth/logout`. Go deletes that `sid` row, clears the cookie, and redirects the browser to Keycloak's end-session page.

Ending a session from the Keycloak console is a different call. Keycloak POSTs a logout token to the client from inside its container, with no browser involved. Set:

- **Front channel logout** off. Petty has no page for that. The browser URL Keycloak would load is not `/auth/logout`, which redirects back to Keycloak.
- **Backchannel logout URL** to `http://<host>:8787/auth/backchannel-logout`, where `<host>` is this machine as seen from the container. `localhost` inside the container is the container. The address is the `petty_default` gateway (`docker network inspect petty_default`). It changes if that network is recreated. Go must accept the connection: `HTTP_ADDR=127.0.0.1:8787` does not.
- **Backchannel logout session required** on, so the token includes `sid`.

A token with a `sid` deletes that one row. Other browsers for the same user stay logged in. A token with a `sub` and no `sid` deletes every row for that user. Keycloak omits `sid` when session required is off, including when only one session was ended.

## Login and register

The `petty` login theme is `deploy/keycloak/themes/login`. It restyles Keycloak's login and register pages with the app palette. Set the login theme to `petty` on the realm and on the `petty-web` client. The client value wins. The logo is `frontend/public/logo.png`, mounted into the theme.

## Email

Registration and "verify your email" are Keycloak's, on the `petty` realm. The password is saved on the registration form before the message goes out. Keycloak composes the message and hands it to whatever SMTP server is set on the realm. This dev realm uses Mailgun (`smtp.mailgun.org`). A Mailgun sandbox domain only delivers to its authorized recipients.
