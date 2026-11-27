## Create the Dropbox app

1. Go to <https://www.dropbox.com/developers/apps> and click **Create app**.
2. **Choose an API:** Scoped access.
3. **Choose the type of access:** **App folder**. Petty can only see
   `Apps/<your app name>/` and never touches the rest of your Dropbox.
4. Name the app (for example `petty-dev-yourname`) and create it.
5. On the **Permissions** tab, tick these scopes and click **Submit**:
   - `account_info.read`
   - `files.content.write`
   - `files.content.read`

   (`files.metadata.read` and `files.metadata.write` are implied by the content
   scopes.) If you change scopes later, existing links must reconnect.

6. On the **Settings** tab:
   - Under **OAuth 2 → Redirect URIs**, add
     `http://localhost:5173/api/providers/dropbox/callback` (the dev frontend
     origin, proxied to the API). For any other deployment, add
     `https://<your host>/api/providers/dropbox/callback`.
   - Copy the **App key** (`DROPBOX_CLIENT_ID`) and **App secret** (`DROPBOX_CLIENT_SECRET`).
7. While the app is in _development_ status, only you (and users you add on
   the Settings tab, up to 500) can link it. That is fine for development.

## Create the OneDrive app (optional)

OneDrive works with **personal** Microsoft accounts. Petty asks for
`Files.ReadWrite`, `User.Read` (the account name) and `offline_access` (refresh
tokens). It only ever reads and writes its own folder, `Apps/<app name>/`, but
it asks for the whole drive: since August 2026, apps newly consented with only
`Files.ReadWrite.AppFolder` get `403 accessDenied` on every drive call
([onedrive-api-docs #1929](https://github.com/OneDrive/onedrive-api-docs/issues/1929),
[#1930](https://github.com/OneDrive/onedrive-api-docs/issues/1930)), and
`Files.ReadWrite` is the only reported workaround. It also lets Petty read
the storage quota.

1. You need a Microsoft Entra tenant to register an app in. A free Azure account
   comes with one (its **Default Directory**): sign up at
   <https://azure.microsoft.com/free>.
2. In the [Microsoft Entra admin center](https://entra.microsoft.com), go to
   **Entra ID → App registrations → New registration**.
   - **Name:** for example `Petty`. The app folder is created as
     `Apps/<this name>/` in each linked OneDrive.
   - **Supported account types:** **Personal accounts only**.
   - **Redirect URI:** platform **Web**,
     `http://localhost:5173/api/providers/onedrive/callback` (for other
     deployments, `https://<your host>/api/providers/onedrive/callback`).
3. Copy the **Application (client) ID** from the overview page into
   `ONEDRIVE_CLIENT_ID`.
4. **Certificates & secrets → Client secrets → New client secret.** Copy the
   secret's **Value** (shown once) into `ONEDRIVE_CLIENT_SECRET`. Note the
   expiry date: create a new secret before it.
5. **API permissions → Add a permission → Microsoft Graph → Delegated
   permissions:** add `Files.ReadWrite` and `offline_access` (`User.Read` is
   there already). Each user consents when they connect, and Microsoft's
   consent screen will say the app can access all their files.

Microsoft issues a new refresh token on every refresh. The adapter saves each
one (encrypted, like the first), so a linked OneDrive keeps working past the
tokens' 90-day lifetime. Microsoft has no API for an app to revoke a personal
account's token, so unlinking only deletes Petty's copy; remove access at
<https://account.live.com/consent/Manage>.

## Create the Google Drive app (optional)

Petty asks for the full `drive` scope, which Google classes as **restricted**.
The narrower `drive.file` only shows an app the files it created itself, so photos
you add to the `Petty` folder through the Drive website or apps would never be
imported. Petty only reads the `Petty` folder it created at the root of My
Drive (a folder you make with the same name is left alone). A `Unicloud` folder
from before the app was renamed is renamed to `Petty` on first use (Box does the
same), so existing photos stay in the library. Drive has no
browser-openable download links, so originals are streamed through the server
(`/api/media/{id}/original/content`, with Range support for video seeking).

A restricted scope needs Google's verification and a security assessment only for
an app offered to the public. For personal use (just you, or fewer than 100 users
you know) it works unverified: the consent screen shows a "Google hasn't verified
this app" warning once, which you pass with **Advanced → Go to Petty**.

1. In the [Google Cloud console](https://console.cloud.google.com), create a
   project (or pick one), then **APIs & Services → Library → Google Drive API →
   Enable**.
2. **Google Auth Platform** (formerly _OAuth consent screen_) **→ Get started**:
   app name `Petty`, your email as support and developer contact, audience
   **External**.
3. **Data access → Add or remove scopes:** add
   `https://www.googleapis.com/auth/drive` (listed under restricted scopes).
   Nothing else is needed.
4. **Clients → Create client:** type **Web application**, authorized redirect URI
   `http://localhost:5173/api/providers/gdrive/callback` (for other deployments,
   `https://<your host>/api/providers/gdrive/callback`). Copy the client ID and
   secret into `GDRIVE_CLIENT_ID` and `GDRIVE_CLIENT_SECRET`.
5. **Audience:** while the app is in **Testing**, add your Google account under
   **Test users**, and know that Google expires refresh tokens after **7 days** in
   Testing: the account then shows "needs reconnecting". To avoid that, click
   **Publish app** (In production) and skip verification: the app stays usable
   unverified for you, behind the warning above, capped at 100 users.

Changing the scope of an already linked account needs a reconnect (Providers →
Reconnect) so Google asks for the new permission.

Webhooks: Drive calls `WEBHOOK_BASE_URL` + `/webhooks/gdrive` (HTTPS with a valid
certificate; ngrok works). Nothing is configured in the console for this:
Petty opens a `changes.watch` channel per account when you link it.

## Create the Box app (optional)

Box has no app-only folder, so Petty gets access to the whole Box account and
keeps originals in a `Petty` folder at its root, created when the account is
linked (an existing root folder of that name is used). Photos you add to that
folder through Box are imported. A free Box account has 10 GB, and files over
250 MB are refused (Petty then puts them in another account).

1. In the [Box developer console](https://app.box.com/developers/console),
   **Create Platform App** (Custom App), authentication **User Authentication
   (OAuth 2.0)**.
2. **Configuration:**
   - **OAuth 2.0 Redirect URI:** `http://localhost:5173/api/providers/box/callback`
     (for other deployments, `https://<your host>/api/providers/box/callback`).
   - **Application Scopes:** _Read all files and folders stored in Box_, _Write all
     files and folders stored in Box_, and _Manage webhooks_.
   - Copy the client ID and secret into `BOX_CLIENT_ID` and `BOX_CLIENT_SECRET`.
3. **Webhooks (optional):** on the app's **Webhooks** tab, **Manage Signature
   Keys**, generate a primary and a secondary key and put them in
   `BOX_WEBHOOK_PRIMARY_KEY` / `BOX_WEBHOOK_SECONDARY_KEY`. Webhooks also need
   `WEBHOOK_BASE_URL` (Box only calls HTTPS on port 443; ngrok works). Without
   them Box accounts are polled every 30 seconds, which still catches everything.

Box's docs don't mention PKCE, so the code exchange uses the client secret only.
Refresh tokens are single use (each refresh returns a new one, saved encrypted)
and expire after 60 days unused; Petty refreshes far more often than that.
