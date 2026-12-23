package frigate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Version returns the Frigate version string, such as "0.18.4-e078001".
func (c *Client) Version(ctx context.Context) (string, error) {
	resp, err := c.Do(ctx, http.MethodGet, "/version", nil, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	// Some versions answer with a JSON string.
	var js string
	if json.Unmarshal([]byte(s), &js) == nil {
		s = js
	}
	return s, nil
}

// Stats is the part of /api/stats that most tools look at. Raw holds the whole response.
type Stats struct {
	Service   ServiceStats             `json:"service"`
	Cameras   map[string]CameraStats   `json:"cameras"`
	Detectors map[string]DetectorStats `json:"detectors"`

	CameraFPS    float64 `json:"camera_fps"`
	ProcessFPS   float64 `json:"process_fps"`
	SkippedFPS   float64 `json:"skipped_fps"`
	DetectionFPS float64 `json:"detection_fps"`

	Raw json.RawMessage `json:"-"`
}

// ServiceStats is stats.service.
type ServiceStats struct {
	Uptime        int64                   `json:"uptime"` // seconds
	Version       string                  `json:"version"`
	LatestVersion string                  `json:"latest_version"`
	LastUpdated   Timestamp               `json:"last_updated"`
	Storage       map[string]StorageStats `json:"storage"` // keyed by mount path
}

// StorageStats describes one storage mount. Sizes are in MiB.
type StorageStats struct {
	Total     float64 `json:"total"`
	Used      float64 `json:"used"`
	Free      float64 `json:"free"`
	MountType string  `json:"mount_type"`
}

// CameraStats is one entry of stats.cameras.
type CameraStats struct {
	CameraFPS        float64 `json:"camera_fps"`
	ProcessFPS       float64 `json:"process_fps"`
	SkippedFPS       float64 `json:"skipped_fps"`
	DetectionFPS     float64 `json:"detection_fps"`
	DetectionEnabled bool    `json:"detection_enabled"`
	PID              int     `json:"pid"`
	CapturePID       int     `json:"capture_pid"`
	FFmpegPID        int     `json:"ffmpeg_pid"`
	AudioRMS         float64 `json:"audio_rms"`
	AudioDBFS        float64 `json:"audio_dBFS"`
}

// DetectorStats is one entry of stats.detectors.
type DetectorStats struct {
	InferenceSpeed float64   `json:"inference_speed"` // milliseconds
	DetectionStart Timestamp `json:"detection_start"`
	PID            int       `json:"pid"`
}

// Stats returns /api/stats.
func (c *Client) Stats(ctx context.Context) (*Stats, error) {
	var raw json.RawMessage
	if err := c.GetJSON(ctx, "/stats", nil, &raw); err != nil {
		return nil, err
	}
	var s Stats
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	s.Raw = raw
	return &s, nil
}

// Config returns the running config as JSON. Decode the parts you need into your own types; the full
// config has hundreds of fields and changes between releases.
func (c *Client) Config(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.GetJSON(ctx, "/config", nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// CameraNames returns the configured camera names, sorted.
func (c *Client) CameraNames(ctx context.Context) ([]string, error) {
	var cfg struct {
		Cameras map[string]json.RawMessage `json:"cameras"`
	}
	if err := c.GetJSON(ctx, "/config", nil, &cfg); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Cameras))
	for n := range cfg.Cameras {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}
