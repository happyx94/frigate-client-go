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

Also covered: review items (`Reviews`, `MarkReviewed`), sub labels, descriptions, retain and delete, manual events
(`CreateEvent`, `EndEvent`), snapshots, thumbnails, clips, the latest camera frame, `/stats`, `/config` and
`/version`. For anything else, `GetJSON` and `Do` send an authenticated request to any API path.

## Auth

Port 5000 has no auth. On the authenticated port (8971 by default) either pass a user and password, and the client
logs in on the first 401 and keeps the token:

```go
c, err := frigate.New("https://frigate.example.com:8971", frigate.WithLogin("viewer", os.Getenv("FRIGATE_PASSWORD")))
```

or pass a JWT you already have with `WithToken`. Frigate rate limits `/login`, so reuse one client.

If you changed `auth.cookie_name` in your Frigate config, set `WithCookieName` to match.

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

## Notes

- Frigate sends times as float Unix seconds. They decode to `frigate.Timestamp`; call `.Time()` for a `time.Time`.
- In MQTT and websocket messages, `sub_label` and `recognized_license_plate` can be a string, a `[name, score]`
  pair or null, so they decode into `frigate.ScoredName`. REST events send plain strings, with the scores in
  `Data.SubLabelScore` and `Data.RecognizedLicensePlateScore`.
- Event boxes from the REST API are relative (0 to 1) `[x, y, w, h]`. Boxes in MQTT messages are pixels
  `[x1, y1, x2, y2]`. That is how Frigate sends them.

## License

Apache-2.0. See [LICENSE](LICENSE).

Frigate is a trademark of Frigate, Inc. The name is used here only to say what this library works with.
