// Package frigate is an unofficial Go client for the Frigate NVR HTTP API, plus typed decoders for the
// messages Frigate publishes over MQTT and its websocket.
//
// The REST side covers what notification bots, exporters and sync tools usually need: tracked objects
// (events), review items and their counts, timelines, recordings, exports, snapshots, clips,
// thumbnails, live frames, stats and config. Anything else is one call away through [Client.GetJSON]
// and [Client.Do].
//
// The message side decodes frigate/events, frigate/reviews, frigate/tracked_object_update and
// frigate/triggers payloads into structs. It has no MQTT dependency: hand it the topic and payload
// from whatever client you already use.
//
// Frigate sends times as Unix seconds with a fraction. They are kept as [Timestamp], which converts
// with Time.
//
// Not affiliated with or endorsed by Frigate, Inc.
package frigate
