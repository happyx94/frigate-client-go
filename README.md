# frigate-client-go

[![Go Reference](https://pkg.go.dev/badge/github.com/happyx94/frigate-client-go.svg)](https://pkg.go.dev/github.com/happyx94/frigate-client-go)
[![CI](https://github.com/happyx94/frigate-client-go/actions/workflows/ci.yml/badge.svg)](https://github.com/happyx94/frigate-client-go/actions/workflows/ci.yml)

Unofficial Go client for the [Frigate NVR](https://frigate.video) HTTP API, plus typed decoders for the JSON it
publishes over MQTT and its websocket.

frigate-client-go by Lu Labs, maintained by [@happyx94](https://github.com/happyx94). Not affiliated with or endorsed
by Frigate, Inc. or the Frigate project.

Most Go tools around Frigate (notifiers, Telegram bots, exporters, relays) copy the same Event and Review structs and
a handful of REST calls. This package is that code, written once against Frigate's source and tested against the
payloads in Frigate's docs. It has no dependencies outside the standard library.

## Install

```sh
go get github.com/happyx94/frigate-client-go
```

Needs Go 1.22 or newer. Written against Frigate 0.18. Older servers work for the parts of the API they have.

## Usage

```go
c, err := frigate.New("http://frigate.local:5000")
if err != nil {
	log.Fatal(err)
}

events, err := c.Events(ctx, frigate.EventsQuery{
	Cameras:     []string{"front_door"},
	Labels:      []string{"person"},
	After:       time.Now().Add(-time.Hour),
	HasSnapshot: frigate.Bool(true),
})
if err != nil {
	log.Fatal(err)
}
for _, e := range events {
	jpg, err := c.EventSnapshot(ctx, e.ID, &frigate.SnapshotOptions{BoundingBox: true, Height: 480})
	// ...
}
```

Also covered: review items (`Reviews`, `MarkReviewed`, `ReviewSummary` for alert and detection counts, `DeleteReviews`),
sub labels and plates (`SetSubLabel`, `SetRecognizedLicensePlate`), descriptions, retain (removed in Frigate 0.19) and delete, manual events
(`CreateEvent`, `EndEvent`), an object's `Timeline` (seen, entered a zone, stopped, gone), the values in use for filter
menus (`Labels`, `SubLabels`, `RecognizedLicensePlates`), recordings (`Recordings`, `RecordingsSummary`, `RecordingDays`, `RecordingGaps`,
`RecordingClip`), exports and export cases (`StartExport`, `StartExports`, `WaitForExport`, `ExportVideo`,
`ExportCases`, `DeleteExports`), snapshots, thumbnails, clips, the latest camera frame, `/stats`, `/config` and `/version`. For anything else,
`GetJSON` and `Do` send an authenticated request to any API path.

### Review counts and timelines

```go
s, err := c.ReviewSummary(ctx, frigate.ReviewSummaryQuery{Cameras: []string{"front_door"}})
if err != nil {
	log.Fatal(err)
}
fmt.Println("unreviewed alerts:", s.Last24Hours.TotalAlert-s.Last24Hours.ReviewedAlert)

steps, err := c.Timeline(ctx, frigate.TimelineQuery{SourceIDs: []string{eventID}})
if err != nil {
	log.Fatal(err)
}
for _, st := range steps {
	fmt.Println(st.Timestamp.Time().Format(time.Kitchen), st.ClassType, st.Data.Zones)
}
```

`ReviewSummary` also gives counts per day, newest first. Frigate applies zones and audio labels to the 24 hour
counts only. `Timeline` is oldest first and Frigate applies the limit after sorting, so without `SourceIDs` you get
the oldest entries.

`DeleteReviews` needs an admin and is permanent: it also deletes every recording segment that overlaps the review
items, for all users. The tracked objects inside stay, but their clips stop playing since they come from those
recordings. Snapshots stay. A review item that is still in progress (no end time yet) is deleted without its
recordings, and Frigate writes it back on its next update.

The plate calls need Frigate 0.16. On older servers they return an error wrapping `errors.ErrUnsupported`.

### Exports

```go
id, err := c.StartExport(ctx, "front_door", start, end, &frigate.ExportOptions{Name: "Package drop"})
if err != nil {
	log.Fatal(err)
}
wctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
defer cancel()
e, err := c.WaitForExport(wctx, id, time.Second)
if err != nil {
	log.Fatal(err)
}
video, err := c.ExportVideo(ctx, *e) // or link to c.ExportVideoURL(*e)
```

Exports run in the background on the server and stay until deleted. Renaming and deleting need an admin.
On Frigate 0.19, `Stream: frigate.ExportStreamSub` (or `Main`, `Auto`) picks the recorded stream; `StartExports`
takes the same option for the whole batch. Older servers ignore it.

### Export cases

Frigate 0.18 can group exports into cases, start many exports in one call and delete or move them in bulk.

```go
res, err := c.StartExports(ctx, []frigate.BatchExportItem{
	{Camera: "front_door", Start: t1, End: t2, Name: "Arrives"},
	{Camera: "driveway", Start: t3, End: t4, Name: "Leaves"},
}, &frigate.BatchExportOptions{NewCaseName: "Package drop"})
// wait on each of res.ExportIDs, then:
zip, err := c.ExportCaseArchive(ctx, res.CaseID) // every finished export in the case
mine, err := c.FindExports(ctx, frigate.ExportsQuery{CaseID: res.CaseID})
```

`ExportCases`, `ExportCase`, `CreateExportCase`, `UpdateExportCase` and `DeleteExportCase` manage cases,
`AssignExports` moves exports in or out of one, `DeleteExports` deletes several at once and `ExportJobs` lists
queued and running exports. Changing cases, filing into an existing case and deleting need an admin; any user who
can see the cameras can start a batch into a new case. On older servers these calls return an error wrapping
`errors.ErrUnsupported` (check for it before `IsNotFound`), except `DeleteExports`, which deletes one export at a
time there, and `FindExports`, which filters on the client. `ExportThumbnail` fetches an export's preview image on
any version.

## Auth

Port 5000 has no auth. On the authenticated port (8971 by default) either pass a user and password, and the client
logs in on the first 401 and keeps the token:

```go
c, err := frigate.New("https://frigate.example.com:8971", frigate.WithLogin("viewer", os.Getenv("FRIGATE_PASSWORD")))
```

or pass a JWT you already have with `WithToken`. Frigate rate limits `/login`, so reuse one client.

If you changed `auth.cookie_name` in your Frigate config, set `WithCookieName` to match.

### Behind a proxy

If `proxy.auth_secret` is set in your Frigate config, Frigate turns away every authenticated request that doesn't
carry the secret, even one with a valid token. Pass it with `WithProxyAuth`, along with the user and role headers
when your proxy does the auth:

```go
c, err := frigate.New(url,
	frigate.WithLogin("viewer", password),
	frigate.WithProxyAuth(frigate.ProxyAuth{Secret: os.Getenv("FRIGATE_PROXY_SECRET")}),
)
```

`WithHeader` adds any other header your proxy wants, such as an access token. Headers are checked in `New`:
duplicates, line breaks, non-ASCII values and headers the client sets itself are refused, and errors never repeat
the value. Redirects to another origin are refused, so none of this reaches another server.

### Cookie mode

Frigate only refreshes a token that arrives as its session cookie. With `WithTokenTransport(frigate.TokenCookie)`
the client sends the token that way and keeps each refreshed one, so a stored token keeps working as long as it is
used. Read `Token()` before you save it. Cookie mode also leaves `Authorization` free for a proxy's basic auth:

```go
c, err := frigate.New(url,
	frigate.WithTokenTransport(frigate.TokenCookie),
	frigate.WithLogin("viewer", password),
	frigate.WithHeader("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("proxyuser:proxypass"))),
)
```

Frigate only refreshes on the authenticated port, close to the end of `auth.refresh_time`.

### Players and image loaders

`RequestHeaders()` returns the headers a request carries right now, for players or image loaders that fetch
`ClipURL`, `SnapshotURL` and the like themselves. A refresh the player gets back doesn't reach the client, so take
fresh headers after `Token()` changes.

## MQTT and websocket

`DecodeMQTT` turns a Frigate MQTT message into a typed value. It works with any MQTT client, for example
[paho.mqtt.golang](https://github.com/eclipse-paho/paho.mqtt.golang):

```go
client.Subscribe("frigate/#", 0, func(_ mqtt.Client, m mqtt.Message) {
	msg, err := frigate.DecodeMQTT("frigate", m.Topic(), m.Payload())
	if err != nil {
		return // errors.Is(err, frigate.ErrUnhandledTopic) for counts, ON/OFF states and so on
	}
	switch m := msg.(type) {
	case *frigate.ReviewMessage:
		if m.BecameAlert() {
			notify(m.After.Camera, m.After.Data.Objects)
		}
	case *frigate.EventMessage:
		for _, zone := range m.ZonesEntered() {
			log.Printf("%s entered %s", m.After.Label, zone)
		}
	case *frigate.TrackedObjectUpdate:
		// face, lpr, classification and GenAI description results
	}
})
```

Handled topics: `events`, `reviews`, `tracked_object_update`, `triggers` and `available`. For Frigate's websocket at
`/ws`, pass each frame to `DecodeWS`.

## Examples

Two small programs in [examples/](https://github.com/happyx94/frigate-client-go/tree/main/examples). Run them from a
clone of this repo with `go run`, or copy one into your own module:

- [alerts-to-ntfy](https://github.com/happyx94/frigate-client-go/blob/main/examples/alerts-to-ntfy/main.go) sends a
  push notification through [ntfy](https://ntfy.sh) for each new alert, with the snapshot attached and, if you set
  `FRIGATE_PUBLIC_URL`, a link to the alert in Frigate. It polls the REST API, so it needs no MQTT broker.

  ```sh
  FRIGATE_URL=http://frigate.local:5000 NTFY_URL=https://ntfy.sh/my-cameras \
    go run ./examples/alerts-to-ntfy
  ```

- [save-alert-clips](https://github.com/happyx94/frigate-client-go/blob/main/examples/save-alert-clips/main.go) saves
  the MP4 of each alert from the last day to a folder and skips the ones already there. Run it from cron to keep a
  copy of alerts off the Frigate box. Alerts that ended less than 2 minutes ago are left for the next run, so clips
  aren't cut short.

  ```sh
  FRIGATE_URL=http://frigate.local:5000 \
    go run ./examples/save-alert-clips -mark-reviewed ./clips
  ```

Both are tested against a fake Frigate (and alerts-to-ntfy against a fake ntfy), so they stay in step with the
client. The comment at the top
of each file lists every setting.

## Notes

- Frigate sends times as float Unix seconds. They decode to `frigate.Timestamp`; call `.Time()` for a `time.Time`.
- In MQTT and websocket messages, `sub_label` and `recognized_license_plate` can be a string, a `[name, score]`
  pair or null, so they decode into `frigate.ScoredName`. REST events send plain strings, with the scores in
  `Data.SubLabelScore` and `Data.RecognizedLicensePlateScore`.
- Calls that read a whole body (JSON, snapshots, thumbnails, the latest frame) stop at 64 MiB by default and return
  a `*TooLargeError`. Change it with `WithMaxResponseSize`; clips and `Do` stream and are not capped.
- `RecordingClip` copies the stream without re-encoding, so it starts at the keyframe at or before `start` and can
  run a little long. Frigate starts streaming before the clip is done, so a failure part way through gives a short
  file, not an error. A range with nothing recorded is a 400 `*APIError` on Frigate 0.17 and later; 0.15 and 0.16
  send an empty 200 and 0.14 a 500. `ReviewClip` needs Frigate 0.18; on older servers use `RecordingClip` with the
  item's start and end.
- Frigate 0.18 changed the export endpoints: timelapses moved to a custom export endpoint, deletes became a bulk
  call, and queued exports got a jobs API. The export calls handle both, back to 0.15. On servers before 0.18 a
  failed export just disappears, so `WaitForExport` runs until its context ends.
- Frigate 0.18.4 answers 500 to `GET /exports/{id}` for an export that is in a case, because it can't encode the
  case's dates. `Export` and `WaitForExport` then find the export in the list instead.
- Review marks are per user. Frigate queues its database writes, so a mark can take a few seconds to show up in
  `Reviews`.
- Event boxes from the REST API are relative (0 to 1) `[x, y, w, h]`. Boxes in MQTT messages are pixels
  `[x1, y1, x2, y2]`. That is how Frigate sends them.

## Other languages

The same client exists in four languages. All four cover the same REST calls: events, review items, recordings,
exports, media, system info and login or proxy auth. They differ in what else they ship.

| Language | Repo | Package | MQTT and websocket decoders | Runtime |
| --- | --- | --- | --- | --- |
| TypeScript / JavaScript | [frigate-client-js](https://github.com/happyx94/frigate-client-js) | [npm: `frigate-client`](https://www.npmjs.com/package/frigate-client) | Yes | No dependencies, Node 20+, Deno, Bun, browsers |
| Rust | [frigate-client-rs](https://github.com/happyx94/frigate-client-rs) | [crates.io: `frigate-client`](https://crates.io/crates/frigate-client) | Yes | tokio and reqwest, MSRV 1.85 |
| Swift | [frigate-client-swift](https://github.com/happyx94/frigate-client-swift) | [Swift Package Index: `FrigateKit`](https://swiftpackageindex.com/happyx94/frigate-client-swift) | Yes | No dependencies, Apple platforms, Linux, Android |

## License

Apache-2.0. See [LICENSE](LICENSE).

Frigate is a trademark of Frigate, Inc. The name is used here only to say what this library works with.
