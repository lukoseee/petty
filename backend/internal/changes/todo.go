package changes

// Notifiers still to write. Each implements ChangeNotifier and only emits
// AccountChanged; its provider adapter implements provider.DeltaSource. Nothing
// else (Dispatcher, DeltaSyncer, Poller) changes.
//
// TODO(google-drive): GoogleDriveNotifier.
//   - Subscribe: changes.watch with a channel id + token; store the channel and
//     its resourceId per account (Unsubscribe calls channels.stop).
//   - RegisterRoutes: POST /webhooks/gdrive; verify X-Goog-Channel-Token, map
//     X-Goog-Channel-ID to the account, ignore X-Goog-Resource-State "sync".
//   - RenewSubscriptions: channels expire (about a week at most); re-watch
//     the ones close to expiry.
//   - Delta: changes.list with a pageToken (changes.getStartPageToken for "").
//
// TODO(onedrive): OneDriveNotifier.
//   - Subscribe: POST /subscriptions (resource "/me/drive/root",
//     changeType "updated") with a clientState secret; store the subscription
//     id per account (Unsubscribe deletes it).
//   - RegisterRoutes: POST /webhooks/onedrive; answer the validationToken
//     handshake, check clientState, map subscriptionId to the account.
//   - RenewSubscriptions: subscriptions expire (days); PATCH expirationDateTime.
//   - Delta: /me/drive/special/approot/delta with the deltaLink as cursor.
//
// TODO(box): BoxNotifier.
//   - Subscribe: create a webhook (v2) on the app's folder; store its id per
//     account (Unsubscribe deletes it).
//   - RegisterRoutes: POST /webhooks/box; verify box-signature-primary /
//     -secondary (HMAC-SHA256 with the primary/secondary keys).
//   - RenewSubscriptions: no-op (Box webhooks do not expire).
//   - Delta: the events API with stream_position as the cursor.
