package frigate_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func Example() {
	c, err := frigate.New("https://frigate.example.com:8971",
		frigate.WithLogin("viewer", os.Getenv("FRIGATE_PASSWORD")))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	events, err := c.Events(ctx, frigate.EventsQuery{
		Labels:      []string{"person"},
		After:       time.Now().Add(-time.Hour),
		HasSnapshot: frigate.Bool(true),
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range events {
		jpg, err := c.EventSnapshot(ctx, e.ID, &frigate.SnapshotOptions{BoundingBox: true, Height: 480})
		if err != nil {
			log.Print(err)
			continue
		}
		fmt.Printf("%s on %s at %s, %d byte snapshot\n", e.Label, e.Camera, e.StartTime.Time().Format(time.Kitchen), len(jpg))
	}
}

// Plug DecodeMQTT into the message handler of any MQTT client.
func ExampleDecodeMQTT() {
	handle := func(topic string, payload []byte) {
		msg, err := frigate.DecodeMQTT(frigate.DefaultTopicPrefix, topic, payload)
		if errors.Is(err, frigate.ErrUnhandledTopic) {
			return
		}
		if err != nil {
			log.Print(err)
			return
		}
		switch m := msg.(type) {
		case *frigate.ReviewMessage:
			if m.BecameAlert() {
				fmt.Printf("alert on %s: %v\n", m.After.Camera, m.After.Data.Objects)
			}
		case *frigate.EventMessage:
			for _, z := range m.ZonesEntered() {
				fmt.Printf("%s entered %s\n", m.After.Label, z)
			}
		case *frigate.TrackedObjectUpdate:
			if m.Type == frigate.UpdateLPR {
				fmt.Printf("plate %s on %s\n", m.Plate, m.Camera)
			}
		}
	}

	handle("frigate/reviews", []byte(`{"type":"new","before":{"camera":"driveway","severity":"alert"},"after":{"camera":"driveway","severity":"alert","data":{"objects":["car"]}}}`))
	handle("frigate/tracked_object_update", []byte(`{"type":"lpr","id":"1.2-ab","camera":"driveway","plate":"7XYZ123","score":0.9}`))
	handle("frigate/driveway/car", []byte("1"))
	// Output:
	// alert on driveway: [car]
	// plate 7XYZ123 on driveway
}

// Save the last ten minutes of a camera as an MP4.
func ExampleClient_RecordingClip() {
	c, err := frigate.New("http://frigate.local:5000")
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	end := time.Now()
	clip, err := c.RecordingClip(ctx, "front_door", end.Add(-10*time.Minute), end)
	if err != nil {
		log.Fatal(err)
	}
	defer clip.Close()
	f, err := os.Create("front_door.mp4")
	if err != nil {
		log.Fatal(err)
	}
	if _, err := io.Copy(f, clip); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}
