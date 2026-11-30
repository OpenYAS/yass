package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Client talks to a yassd (or any YASS gateway) over its UNIX socket.
// It is safe for concurrent use.
type Client struct {
	socketPath string
	token      string
	hc         *http.Client
	streamHC   *http.Client
}

// Dial creates a client for the given socket path. The token is optional
// for read-only endpoints.
func Dial(socketPath, token string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "unix", socketPath)
		},
		ResponseHeaderTimeout: 5 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	return &Client{
		socketPath: socketPath,
		token:      token,
		hc:         &http.Client{Timeout: 10 * time.Second, Transport: transport},
		// A stream has no whole-response deadline; only dialing and headers
		// are bounded. The caller owns its lifetime through ctx.
		streamHC: &http.Client{Transport: transport},
	}
}

// APIError is a non-2xx response from the gateway.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("yass api: %d %s", e.Status, e.Body)
}

// do performs one request against http://unix over the socket.
func (c *Client) do(ctx context.Context, method, path string, body string) (*http.Response, error) {
	var rd *strings.Reader
	if body != "" {
		rd = strings.NewReader(body)
	} else {
		rd = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.hc.Do(req)
}

// decodeOK asserts a 2xx status and decodes the JSON body into v when it
// is non-nil.
func decodeOK(resp *http.Response, v any) error {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &APIError{Status: resp.StatusCode, Body: string(body)}
	}
	if v == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// Device returns the device capability descriptor.
func (c *Client) Device(ctx context.Context) (capability.Device, error) {
	var d capability.Device
	resp, err := c.do(ctx, http.MethodGet, "/v1/device", "")
	if err != nil {
		return d, err
	}
	err = decodeOK(resp, &d)
	return d, err
}

// Stats returns live system metrics.
func (c *Client) Stats(ctx context.Context) (hal.SystemStats, error) {
	var s hal.SystemStats
	resp, err := c.do(ctx, http.MethodGet, "/v1/system/stats", "")
	if err != nil {
		return s, err
	}
	err = decodeOK(resp, &s)
	return s, err
}

// SetRGB sets the LED ring color.
func (c *Client) SetRGB(ctx context.Context, r, g, b uint8) error {
	body := fmt.Sprintf(`{"r":%d,"g":%d,"b":%d}`, r, g, b)
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/rgb", body)
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// SetPixelRGB sets the color of an individually addressable LED by index.
func (c *Client) SetPixelRGB(ctx context.Context, index int, r, g, b uint8) error {
	body := fmt.Sprintf(`{"index":%d,"r":%d,"g":%d,"b":%d}`, index, r, g, b)
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/pixel", body)
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// SetAllRGB sets colors for all individually addressable LEDs simultaneously.
func (c *Client) SetAllRGB(ctx context.Context, colors [][3]uint8) error {
	var payload struct {
		Colors [][3]int `json:"colors"`
	}
	for _, col := range colors {
		payload.Colors = append(payload.Colors, [3]int{int(col[0]), int(col[1]), int(col[2])})
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/all", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// SetState applies a named LED state ("listening", "off", ...).
func (c *Client) SetState(ctx context.Context, state string) error {
	b, _ := json.Marshal(map[string]string{"state": state})
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/state", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// PlayPattern starts a firmware pattern by name.
func (c *Client) PlayPattern(ctx context.Context, name string) error {
	b, _ := json.Marshal(map[string]string{"name": name})
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/pattern", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// PlayPatternData starts a .led animation from inline data.
func (c *Client) PlayPatternData(ctx context.Context, data string) error {
	b, _ := json.Marshal(map[string]string{"data": data})
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/pattern", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// StopLED stops LED output.
func (c *Client) StopLED(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodPost, "/v1/led/stop", "")
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// LEDInfo describes runtime LED capabilities and addressable LED count.
type LEDInfo struct {
	RGBAvailable     bool `json:"rgb_available"`
	PatternAvailable bool `json:"pattern_available"`
	Addressable      bool `json:"addressable"`
	LEDCount         int  `json:"led_count"`
}

// LEDInfo queries runtime LED capabilities and pixel count.
func (c *Client) LEDInfo(ctx context.Context) (LEDInfo, error) {
	var out LEDInfo
	resp, err := c.do(ctx, http.MethodGet, "/v1/led/info", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// MicGainInfo describes hardware microphone input gain bounds, value, and source
// ("hardware", "cached", or "unknown").
type MicGainInfo struct {
	Min    int    `json:"min"`
	Max    int    `json:"max"`
	Gain   int    `json:"gain,omitempty"`
	Known  bool   `json:"known"`
	Source string `json:"source,omitempty"`
}

// MicGain returns the hardware microphone input gain bounds and last known setting.
func (c *Client) MicGain(ctx context.Context) (MicGainInfo, error) {
	var out MicGainInfo
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/mic_gain", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// SetMicGain sets the hardware microphone input gain.
func (c *Client) SetMicGain(ctx context.Context, gain int) error {
	b, _ := json.Marshal(map[string]int{"gain": gain})
	resp, err := c.do(ctx, http.MethodPost, "/v1/audio/mic_gain", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// Volume returns the current volume.
func (c *Client) Volume(ctx context.Context) (int, error) {
	var out struct {
		Volume int `json:"volume"`
	}
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/volume", "")
	if err != nil {
		return 0, err
	}
	err = decodeOK(resp, &out)
	return out.Volume, err
}

// StreamInfo returns native multichannel capture format metadata.
func (c *Client) StreamInfo(ctx context.Context) (hal.AudioStreamInfo, error) {
	var s hal.AudioStreamInfo
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/streaminfo", "")
	if err != nil {
		return s, err
	}
	err = decodeOK(resp, &s)
	return s, err
}

// AudioFormats returns supported playback, capture, mute, and multichannel formats.
func (c *Client) AudioFormats(ctx context.Context) (hal.AudioFormatCapabilities, error) {
	var out hal.AudioFormatCapabilities
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/formats", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// SetVolume sets the volume (0..100).
func (c *Client) SetVolume(ctx context.Context, volume int) error {
	b, _ := json.Marshal(map[string]int{"volume": volume})
	resp, err := c.do(ctx, http.MethodPost, "/v1/audio/volume", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// Muted reports the hardware mute state.
func (c *Client) Muted(ctx context.Context) (bool, error) {
	var out struct {
		Muted bool `json:"muted"`
	}
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/mute", "")
	if err != nil {
		return false, err
	}
	err = decodeOK(resp, &out)
	return out.Muted, err
}

// SetMuted controls the hardware mute, when supported.
func (c *Client) SetMuted(ctx context.Context, muted bool) error {
	b, _ := json.Marshal(map[string]bool{"muted": muted})
	resp, err := c.do(ctx, http.MethodPost, "/v1/audio/mute", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// Chime plays a named feedback tone ("activation", "cancel", "error").
func (c *Client) Chime(ctx context.Context, name string) error {
	b, _ := json.Marshal(map[string]string{"name": name})
	resp, err := c.do(ctx, http.MethodPost, "/v1/audio/chime", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// DisplayText writes text to the display, when available.
func (c *Client) DisplayText(ctx context.Context, text string) error {
	b, _ := json.Marshal(map[string]string{"text": text})
	resp, err := c.do(ctx, http.MethodPost, "/v1/display/text", string(b))
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// DisplayClear clears the display, when available.
func (c *Client) DisplayClear(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodPost, "/v1/display/clear", "")
	if err != nil {
		return err
	}
	return decodeOK(resp, nil)
}

// DisplayAvailable reports whether the text display backend is currently available.
func (c *Client) DisplayAvailable(ctx context.Context) (bool, error) {
	var out struct {
		Available bool `json:"available"`
	}
	resp, err := c.do(ctx, http.MethodGet, "/v1/display/state", "")
	if err != nil {
		return false, err
	}
	err = decodeOK(resp, &out)
	return out.Available, err
}

// MicMute returns the hardware microphone mute state and whether it is reliably known.
func (c *Client) MicMute(ctx context.Context) (muted bool, known bool, err error) {
	resp, err := c.do(ctx, http.MethodGet, "/v1/input/mic_mute", "")
	if err != nil {
		return false, false, err
	}
	var out struct {
		Muted bool `json:"muted"`
		Known bool `json:"known"`
	}
	if err := decodeOK(resp, &out); err != nil {
		return false, false, err
	}
	return out.Muted, out.Known, nil
}

// Event is one event received from the stream.
type Event struct {
	Type   string          `json:"type"`
	Source string          `json:"source"`
	Data   json.RawMessage `json:"data,omitempty"`
	Time   time.Time       `json:"time"`
}

// Events subscribes to the event stream. The channel closes when ctx is
// done or the server ends the stream. Errors are reported on errCh.
func (c *Client) Events(ctx context.Context) (<-chan Event, <-chan error) {
	out := make(chan Event, 32)
	errCh := make(chan error, 1)
	go func() {
		defer close(out)
		defer close(errCh)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/v1/events", nil)
		if err != nil {
			errCh <- err
			return
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := c.streamHC.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				errCh <- err
			}
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			errCh <- &APIError{Status: resp.StatusCode}
			return
		}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				select {
				case errCh <- fmt.Errorf("bad event line: %w", err):
				default:
				}
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
			select {
			case errCh <- err:
			default:
			}
		}
	}()
	return out, errCh
}
