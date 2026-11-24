package changes

// Notifiers still to write (Dropbox, OneDrive and Google Drive are done; see
// their packages). Each implements ChangeNotifier and only emits
// AccountChanged; its provider adapter implements provider.DeltaSource.
// Nothing else (Dispatcher, DeltaSyncer, Poller) changes.
//
// TODO(box): BoxNotifier.
//   - Subscribe: create a webhook (v2) on the app's folder; store its id per
//     account (Unsubscribe deletes it).
//   - RegisterRoutes: POST /webhooks/box; verify box-signature-primary /
//     -secondary (HMAC-SHA256 with the primary/secondary keys).
//   - RenewSubscriptions: no-op (Box webhooks do not expire).
//   - Delta: the events API with stream_position as the cursor.
