# Changelog

## 0.7.0

- `ExportOptions.Stream` and `BatchExportOptions.Stream` pick the recorded stream to export from (`ExportStreamAuto`,
  `ExportStreamMain`, `ExportStreamSub`). Frigate 0.19 can record sub streams, often kept longer than the main one,
  so a clip can still be exported after the main recordings expired. Needs Frigate 0.19; older servers ignore it.
  The field is only sent when set, so requests to older servers are unchanged. Timelapse exports don't send it.
- `RetainEvent` and `EventsQuery.Favorites` are deprecated. Frigate 0.19 removed the retain endpoints and the
  favorites filter. They still work on 0.18 and older.

## 0.6.4

- `Timestamp` rejects `"nan"`, `"inf"` and `"infinity"` strings with the usual bad timestamp error. They used to decode,
  and `Time()` then gave a date in the year 292277026596. `Time()` also returns the zero time for a NaN, infinite or
  out-of-range value instead of that date.
- The `save-alert-clips` example counts a 404 as a failure instead of no recording. No Frigate version answers
  404 for a range with nothing recorded, so a 404 means a wrong URL or a proxy problem.

## 0.6.3

- `RecordingClip` and `RecordingClipURL` send a whole time as `1766900000.0` when the other one has a fraction.
  Frigate 0.14 only routes two whole times or two with a decimal point, so a mix got a 404 there. `StartExport`
  formats its times the same way, though exports still need Frigate 0.15.
- Docs: `ReviewClip` needs Frigate 0.18. The 400 for a clip range with nothing recorded is 0.17 and later; 0.15 and
  0.16 send an empty 200 and 0.14 a 500.
- The `save-alert-clips` example widens each alert to whole seconds, so it works on 0.14 whatever the library
  version.

## 0.6.2

- `RecognizedLicensePlates` returns an error wrapping `errors.ErrUnsupported` on Frigate before 0.16 instead of a
  plain 404. That path lands on the camera stream route there, which answers "Camera not found".
  `SetRecognizedLicensePlate` does the same on a server without the route.
- `SetRecognizedLicensePlate` returns an error before sending for a plate over 100 characters or a score below 0,
  above 1, NaN or Inf, instead of a 422 from Frigate. A negative score used to be dropped quietly. 0 still leaves the
  score out.

## 0.6.1

- `Timeline` skips an entry that won't decode, such as one with a bad timestamp, instead of failing the call.
- A `TimelineData` field that only partly decodes is now left zero instead of half filled.
- `TimelineData` has `ComputedScore`.
- `MarkReviewed` and `MarkUnreviewed` reject empty IDs and send repeats once, like `DeleteReviews`.
- `ReviewSummary` counts above 2^31-1 are clamped instead of read as 0.
- Docs: `DeleteReviews` also stops clips of the tracked objects in those items from playing (snapshots stay), and an
  item still in progress is deleted without its recordings and comes back on Frigate's next update. The
  `TimelineData.Attribute` comment had the string and list shapes the wrong way round.
- The real-Frigate CI now checks that plate edits show up in `RecognizedLicensePlates` and that a successful
  `DeleteReviews` removes the item.

## 0.6.0

- `ReviewSummary` counts alerts and detections, reviewed and total, for the last 24 hours and for each day with
  review items, newest day first. Takes cameras, labels, zones and a time zone. Null sums from Frigate come back as 0.
- `Timeline` lists what happened to tracked objects and manual events, oldest first, by camera or by object ID.
  `TimelineData` decodes each field on its own, so an older entry in another shape doesn't fail the call, and keeps
  the object as sent in `Raw`.
- `Labels`, `SubLabels` and `RecognizedLicensePlates` list the values in use, for filter menus. `splitJoined` splits
  names Frigate stores joined, like `"Alice, Bob"`.
- `SetRecognizedLicensePlate` sets or clears an object's plate, like `SetSubLabel`. Needs an admin.
- `DeleteReviews` deletes review items and every recording segment that overlaps them. Needs an admin. Repeated
  IDs are sent once.
- The real-Frigate CI now checks the lookups, the timeline of a manual event, plate edits, the summary and the
  admin checks on both writes.

## 0.5.1

- `New` no longer repeats a rejected base URL in its error, since a malformed one can carry a password where it
  can't be masked. The errors now just say what is wrong, and a parse failure no longer wraps a `*url.Error`.

## 0.5.0

- Export cases (Frigate 0.18): `ExportCases`, `ExportCase`, `CreateExportCase`, `UpdateExportCase` and
  `DeleteExportCase` (optionally with its exports), `AssignExports` to move exports in or out of a case, and
  `ExportCaseArchive` / `ExportCaseArchiveURL` for a zip of every finished export in a case. `Export` has a
  `CaseID`, and `ExportOptions.CaseID` starts an export straight into a case.
- `StartExports` queues up to `MaxBatchExports` (50) exports in one call, each with its own camera and range,
  optionally into a new or existing case, and returns a result per item.
- `FindExports` filters by case (or no case), cameras and date. Older servers ignore the filters, so it also
  filters on the client.
- `DeleteExports` deletes several exports at once (repeated IDs are sent once); on 0.18 it is all or nothing.
  Older servers get one DELETE per export.
- `ExportJobs` lists queued and running exports. `ExportJob` gains the case and the requested range.
- `ExportThumbnail` and `ExportThumbnailURL` for an export's preview image.
- 0.18-only calls return an error wrapping `errors.ErrUnsupported` on older servers instead of a bare 404 or 405.
- `Export` works around a Frigate 0.18.4 bug that answers 500 for an export in a case by finding it in the list.
- The real-Frigate CI now makes cases, starts a batch, moves, downloads and bulk deletes exports.

## 0.4.0

- Exports: `StartExport` exports a camera's footage between two times, optionally from the preview footage or as a
  25x timelapse. `WaitForExport` polls until the file is ready, `Exports` and `Export` read them, `ExportVideo`
  streams the MP4 (not capped) and `ExportVideoURL` links to it. `RenameExport` and `DeleteExport` need an admin.
  `ExportJob` reads a queued export's progress on Frigate 0.18. On 0.18 a wait for an ID with neither an export
  nor a job ends with the not-found error instead of polling on.
- Works with the 0.18 endpoints and the older ones: timelapse falls back to the old playback option, delete falls
  back to the old per-export DELETE, and rename checks the version for 0.15's form.
- Export reads send `X-Cache-Bypass`, so they skip the 5 second cache Frigate's nginx keeps for API answers and
  a wait or a read right after a rename sees the change.
- The real-Frigate CI makes an export and a timelapse, downloads one, renames it and deletes both.

## 0.3.1

- `RecordingsSummary` sorts days and hours newest first. Frigate builds the summary one UTC offset at a time, so
  across a DST change it sent the older days first and split the day of the change. The
  hour repeated when clocks go back lists the later one first.
- `RecordingGaps` refuses bounds at or before the Unix epoch, or in the year 10000 or later, before sending. Frigate
  walks the range one step at a time, so a far-off bound ties it up for hours or for good. A caller that passed
  `time.Unix(0, 0)` for "from the start" now gets an error; use a real start time. Scale is capped at 2^31-1 seconds,
  like the other clients.
- The real-Frigate CI checks gaps exactly instead of allowing up to half the span missing.

## 0.3.0

- Recordings: `Recordings` lists a camera's segments in a time range, `RecordingsSummary` gives recorded hours per
  day, `RecordingDays` the days with recordings on some or all cameras, and `RecordingGaps` the time ranges with
  nothing recorded (Frigate 0.17+). `RecordingClip` streams an MP4 of any time range and `RecordingClipURL` links to
  it. This matches the Rust client, plus gaps.
- Both time bounds are always sent, since Frigate fixes its own defaults when the server starts and would miss
  anything recorded after that.
- The real-Frigate CI checks segments, the summary, days, gaps and a clip against a recording camera.
- `RecordingClip` refuses a missing start or end, or an end that isn't after the start.

## 0.2.1

- `WithMaxResponseSize` caps how much a call reads into memory: JSON answers, snapshots, thumbnails and the latest
  frame. The default is 64 MiB (`DefaultMaxResponseSize`), checked against `Content-Length` first and then while
  reading. Going over gives a `*TooLargeError`. `n <= 0` turns the cap off. Clips and `Do` stream and are not capped.
  Before this only error bodies had a limit.
- JSON answers are now read into memory before decoding, so the cap covers them too.
- Docs: review marks are per user, and can take a few seconds to show up in `Reviews` since Frigate queues its
  database writes.
- The real-Frigate CI also checks the cap against the latest frame and the config.

## 0.2.0

- `WithProxyAuth` sends Frigate's proxy secret (`X-Proxy-Secret`) and optional user and role headers. Frigate needs
  the secret on every authenticated request once `proxy.auth_secret` is set.
- `WithHeader` adds headers for a proxy in front of Frigate. They are checked in `New`, and errors never repeat a
  value. `ProxyAuth` prints with the secret redacted.
- `WithTokenTransport(TokenCookie)` sends the token as Frigate's session cookie and keeps the refreshed tokens
  Frigate sends back, including on a same-origin redirect. Basic auth in `Authorization` then works together with login.
- `RequestHeaders` returns the headers a request carries, for players and image loaders.
- Redirects to another origin (scheme, host or port) are refused, so the token, the proxy headers and a login
  body never reach another server. If your proxy redirects http to https, use the https URL.
- The `http.Client` passed to `WithHTTPClient` is copied, not changed.
- `New` now refuses a token with a line break (surrounding spaces are trimmed), and in bearer mode an `Authorization`
  header together with `WithToken` or `WithLogin`. `Login` refuses to run in bearer mode when an `Authorization`
  header is set.
- In cookie mode, `Login` only takes the token from the cookie named by `WithCookieName`, which now also names the
  cookie that is sent.
- CI runs against a real Frigate 0.18.4 with a proxy secret set.

## 0.1.0

First release.

- Client for events, review items, media, stats, config and version.
- Login with user and password, or a JWT.
- Typed decoders for MQTT and websocket messages: events, reviews, tracked_object_update, triggers, available.
