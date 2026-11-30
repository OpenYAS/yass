package ipc

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/OpenYAS/yass/pkg/hal"
)

// Version queries SDK, capability contract, and IPC protocol versions from GET /v1/version.
func (c *Client) Version(ctx context.Context) (GatewayInfo, error) {
	var out GatewayInfo
	resp, err := c.do(ctx, http.MethodGet, "/v1/version", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// Ping verifies gateway reachability using GET /v1/version.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Version(ctx)
	return err
}

// HasFeature queries /v1/device and reports whether a capability feature is available.
func (c *Client) HasFeature(ctx context.Context, feature string) (bool, error) {
	dev, err := c.Device(ctx)
	if err != nil {
		return false, err
	}
	return dev.Has(feature), nil
}

// AudioState queries live playback/capture/volume/mute state from GET /v1/audio/state.
func (c *Client) AudioState(ctx context.Context) (hal.AudioState, error) {
	var out hal.AudioState
	resp, err := c.do(ctx, http.MethodGet, "/v1/audio/state", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// DisplayInfo queries display metadata and geometry from GET /v1/display/info.
func (c *Client) DisplayInfo(ctx context.Context) (hal.DisplayInfo, error) {
	var out hal.DisplayInfo
	resp, err := c.do(ctx, http.MethodGet, "/v1/display/info", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// InputState queries mic-mute and button capability metadata from GET /v1/input/state.
func (c *Client) InputState(ctx context.Context) (hal.InputState, error) {
	var out hal.InputState
	resp, err := c.do(ctx, http.MethodGet, "/v1/input/state", "")
	if err != nil {
		return out, err
	}
	err = decodeOK(resp, &out)
	return out, err
}

// StartCapture opens the gated opt-in GET /v1/audio/capture PCM S16_LE stream.
// Requires gateway AllowAudioCapture, PermAudioCapture permission, and unmuted mic.
func (c *Client) StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error) {
	path := "/v1/audio/capture"
	sep := "?"
	if sampleRate > 0 {
		path += fmt.Sprintf("%srate=%d", sep, sampleRate)
		sep = "&"
	}
	if channels > 0 {
		path += fmt.Sprintf("%schannels=%d", sep, channels)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix"+path, nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.streamHC.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &APIError{Status: resp.StatusCode, Body: string(body)}
	}
	return resp.Body, nil
}
