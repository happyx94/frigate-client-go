package frigate

import (
	"encoding/json"
	"testing"
)

func FuzzDecode(f *testing.F) {
	f.Add("frigate/events", []byte(`{"type":"new","before":{},"after":{"sub_label":["a",0.5]}}`))
	f.Add("frigate/reviews", []byte(`{"type":"end","after":{"start_time":"1.5"}}`))
	f.Add("frigate/tracked_object_update", []byte(`{"type":"lpr","timestamp":null}`))
	f.Add("frigate/available", []byte("online"))
	f.Fuzz(func(t *testing.T, topic string, payload []byte) {
		DecodeMQTT(DefaultTopicPrefix, topic, payload)
		frame, _ := json.Marshal(map[string]any{"topic": topic, "payload": string(payload)})
		DecodeWS(frame)
		DecodeWS(payload)
	})
}
