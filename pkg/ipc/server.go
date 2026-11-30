// Package ipc exposes the local YASS API: HTTP over a UNIX domain socket
// with token authentication and permission-scoped access.
//
// No TCP listener is ever created. The socket is created with 0600
// permissions and an existing socket is never replaced, so two daemons
// cannot fight over the same hardware.
package ipc

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/version"
)

// ProtocolVersion reports the supported local IPC protocol version.
const ProtocolVersion = version.IPCProtocol

// Permissions gate mutating endpoints. The master token has all of them;
// application tokens carry the subset listed in their manifest.
type Permission string

const (
	PermLEDWrite        Permission = "led.write"
	PermAudioWrite      Permission = "audio.write"
	PermDisplayWrite    Permission = "display.write"
	PermEventsSubscribe Permission = "events.subscribe"
	PermAudioCapture    Permission = "audio.capture"
)

// Options configures the gateway.
type Options struct {
	// SocketPath is the UNIX socket path (required).
	SocketPath string
	// MasterToken grants all permissions (required, non-empty).
	MasterToken string
	// Logger receives gateway errors; defaults to the standard logger.
	Logger *log.Logger
	// MaxStreams bounds concurrent /v1/events streams.
	MaxStreams int
	// AllowAudioCapture explicitly enables the gated GET /v1/audio/capture
	// endpoint (still requires PermAudioCapture and unmuted hardware mic).
	AllowAudioCapture bool
}

func (o Options) logger() *log.Logger {
	if o.Logger == nil {
		return log.Default()
	}
	return o.Logger
}

// Gateway serves the versioned local API over a UNIX socket.
type Gateway struct {
	h           hal.StationHAL
	caps        capability.Device
	opts        Options
	mux         *http.ServeMux
	server      *http.Server
	reservation *SocketReservation
	startMu     sync.Mutex
	started     bool
	closed      bool
	lifetime    context.Context
	cancel      context.CancelFunc
	closeOnce   sync.Once
	closeErr    error

	tokMu     sync.RWMutex
	toks      map[string][]Permission
	tokNotify chan struct{}

	streamMu sync.Mutex
	streams  int

	captureMu     sync.Mutex
	captureActive bool

	eventBus *events.Bus
}

// NewGateway builds the API server. The HAL and capability descriptor
// must be non-nil; the socket path must fit in a sockaddr_un.
func NewGateway(h hal.StationHAL, caps capability.Device, opts Options) (*Gateway, error) {
	if h == nil {
		return nil, errors.New("HAL is required")
	}
	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	if opts.MaxStreams <= 0 {
		opts.MaxStreams = 8
	}

	lifetime, cancel := context.WithCancel(context.Background())
	g := &Gateway{
		lifetime:  lifetime,
		cancel:    cancel,
		h:         h,
		caps:      caps.Normalize(),
		opts:      opts,
		toks:      map[string][]Permission{},
		tokNotify: make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/version", g.versionInfo)
	mux.HandleFunc("GET /v1/device", g.info)
	mux.HandleFunc("GET /v1/system/stats", g.stats)
	mux.HandleFunc("POST /v1/led/rgb", g.withPerm(PermLEDWrite, g.ledRGB))
	mux.HandleFunc("POST /v1/led/pixel", g.withPerm(PermLEDWrite, g.ledPixel))
	mux.HandleFunc("POST /v1/led/all", g.withPerm(PermLEDWrite, g.ledAll))
	mux.HandleFunc("POST /v1/led/state", g.withPerm(PermLEDWrite, g.ledState))
	mux.HandleFunc("POST /v1/led/pattern", g.withPerm(PermLEDWrite, g.ledPattern))
	mux.HandleFunc("POST /v1/led/stop", g.withPerm(PermLEDWrite, g.ledStop))
	mux.HandleFunc("GET /v1/led/info", g.ledInfo)
	mux.HandleFunc("GET /v1/audio/volume", g.audioVolume)
	mux.HandleFunc("GET /v1/audio/state", g.audioState)
	mux.HandleFunc("GET /v1/audio/streaminfo", g.audioStreamInfo)
	mux.HandleFunc("GET /v1/audio/formats", g.audioFormats)
	mux.HandleFunc("GET /v1/audio/capture", g.withPerm(PermAudioCapture, g.audioCapture))
	mux.HandleFunc("GET /v1/audio/mic_gain", g.audioMicGain)
	mux.HandleFunc("POST /v1/audio/mic_gain", g.withPerm(PermAudioWrite, g.audioSetMicGain))
	mux.HandleFunc("POST /v1/audio/volume", g.withPerm(PermAudioWrite, g.audioSetVolume))
	mux.HandleFunc("GET /v1/audio/mute", g.audioMute)
	mux.HandleFunc("POST /v1/audio/mute", g.withPerm(PermAudioWrite, g.audioSetMute))
	mux.HandleFunc("POST /v1/audio/chime", g.withPerm(PermAudioWrite, g.audioChime))
	mux.HandleFunc("GET /v1/display/state", g.displayState)
	mux.HandleFunc("GET /v1/display/info", g.displayInfo)
	mux.HandleFunc("POST /v1/display/text", g.withPerm(PermDisplayWrite, g.displayText))
	mux.HandleFunc("POST /v1/display/clear", g.withPerm(PermDisplayWrite, g.displayClear))
	mux.HandleFunc("GET /v1/input/mic_mute", g.inputMicMute)
	mux.HandleFunc("GET /v1/input/state", g.inputState)
	mux.HandleFunc("GET /v1/events", g.withPerm(PermEventsSubscribe, g.eventsStream))
	g.mux = mux

	g.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		IdleTimeout:       30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return lifetime },
	}
	return g, nil
}

// Handle registers an extra route on the API mux (for example the app
// manager's /v1/apps). Must be called before Start.
func (g *Gateway) Handle(pattern string, h http.HandlerFunc) {
	g.mux.HandleFunc(pattern, h)
}

// RegisterToken adds an application token with the given permissions.
func (g *Gateway) RegisterToken(token string, perms []Permission) {
	if token == "" {
		return
	}
	g.tokMu.Lock()
	defer g.tokMu.Unlock()
	g.toks[token] = append([]Permission(nil), perms...)
	g.notifyTokChangedLocked()
}

// RevokeToken removes an application token.
func (g *Gateway) RevokeToken(token string) {
	g.tokMu.Lock()
	defer g.tokMu.Unlock()
	delete(g.toks, token)
	g.notifyTokChangedLocked()
}

func (g *Gateway) notifyTokChangedLocked() {
	if g.tokNotify != nil {
		close(g.tokNotify)
	}
	g.tokNotify = make(chan struct{})
}

func (g *Gateway) tokChangedCh() <-chan struct{} {
	g.tokMu.RLock()
	ch := g.tokNotify
	g.tokMu.RUnlock()
	return ch
}

// Start serves the reserved socket, or reserves one if built with NewGateway.
// An existing path is never replaced. Close is terminal, even before Start.
func (g *Gateway) Start() error {
	g.startMu.Lock()
	defer g.startMu.Unlock()
	if g.closed {
		return errors.New("gateway is closed")
	}
	if g.started {
		return errors.New("gateway already started")
	}
	if g.reservation == nil {
		r, err := ReserveSocket(g.opts)
		if err != nil {
			return err
		}
		r.claimed = true
		g.reservation = r
	}
	g.started = true
	ln := g.reservation.ln
	go func() {
		if err := g.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			g.opts.logger().Printf("[ipc] serve: %v", err)
		}
	}()
	return nil
}

// Close cancels accepted animations and streams, then allows at most two
// seconds for HTTP shutdown before force-closing connections. The HAL is
// borrowed: it is not closed here. Close is terminal and idempotent.
func (g *Gateway) Close(ctx context.Context) error {
	g.closeOnce.Do(func() {
		g.startMu.Lock()
		g.closed = true
		g.cancel()
		r := g.reservation
		g.startMu.Unlock()
		shutdownCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		g.closeErr = g.server.Shutdown(shutdownCtx)
		if g.closeErr != nil {
			_ = g.server.Close()
		}
		if r != nil {
			g.closeErr = errors.Join(g.closeErr, r.release())
		}
	})
	return g.closeErr
}

// SocketPath returns the configured socket path (exported form).
func (g *Gateway) SocketPath() string { return g.opts.SocketPath }

// auth checks the bearer token against the master token and registered
// application tokens, and reports whether the required permission is
// granted.
func (g *Gateway) auth(r *http.Request, perm Permission) bool {
	got := r.Header.Get("Authorization")
	if !strings.HasPrefix(got, "Bearer ") {
		return false
	}
	expected := "Bearer " + g.opts.MasterToken
	if len(got) == len(expected) && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1 {
		return true
	}
	g.tokMu.RLock()
	perms, ok := g.toks[strings.TrimPrefix(got, "Bearer ")]
	g.tokMu.RUnlock()
	if !ok {
		return false
	}
	for _, p := range perms {
		if p == perm {
			return true
		}
	}
	return false
}

type permHandler func(w http.ResponseWriter, r *http.Request)

func (g *Gateway) withPerm(perm Permission, h permHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !g.auth(r, perm) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// writeJSON encodes v as the response body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeBody decodes exactly one JSON object of at most limit bytes.
func decodeBody(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	// Bound slow bodies as well as their byte count, including embedded use.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("expected a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("expected exactly one JSON object")
	}
	fields := json.NewDecoder(bytes.NewReader(raw))
	fields.DisallowUnknownFields()
	return fields.Decode(v)
}

// GatewayInfo describes YASS SDK and IPC gateway versions along with device identity.
type GatewayInfo struct {
	SDKVersion           string `json:"sdk_version"`
	CapabilityAPIVersion string `json:"capability_api_version"`
	IPCProtocolVersion   string `json:"ipc_protocol_version"`
	Model                string `json:"model"`
	Platform             string `json:"platform"`
}

func (g *Gateway) versionInfo(w http.ResponseWriter, r *http.Request) {
	v := version.Current()
	writeJSON(w, http.StatusOK, GatewayInfo{
		SDKVersion:           v.SDKVersion,
		CapabilityAPIVersion: capability.APIVersion,
		IPCProtocolVersion:   ProtocolVersion,
		Model:                g.caps.Model,
		Platform:             g.caps.Platform,
	})
}

func (g *Gateway) info(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, g.caps)
}

func (g *Gateway) stats(w http.ResponseWriter, r *http.Request) {
	st, err := g.h.System().Stats()
	if err != nil {
		http.Error(w, "stats unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// ---------- LED ----------

func (g *Gateway) ledRGB(w http.ResponseWriter, r *http.Request) {
	if !g.caps.Has(capability.FeatureLEDRGB) {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	var v struct {
		R int `json:"r"`
		G int `json:"g"`
		B int `json:"b"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if v.R < 0 || v.R > 255 || v.G < 0 || v.G > 255 || v.B < 0 || v.B > 255 {
		http.Error(w, "invalid RGB", http.StatusBadRequest)
		return
	}
	if err := g.h.LED().SetRGB(uint8(v.R), uint8(v.G), uint8(v.B)); err != nil {
		http.Error(w, "LED failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) ledPixel(w http.ResponseWriter, r *http.Request) {
	addr, ok := g.h.LED().(hal.AddressableLED)
	if !ok {
		http.Error(w, "addressable led unsupported", http.StatusNotImplemented)
		return
	}
	var v struct {
		Index int `json:"index"`
		R     int `json:"r"`
		G     int `json:"g"`
		B     int `json:"b"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if v.R < 0 || v.R > 255 || v.G < 0 || v.G > 255 || v.B < 0 || v.B > 255 {
		http.Error(w, "invalid RGB", http.StatusBadRequest)
		return
	}
	if v.Index < 0 || v.Index >= addr.LEDCount() {
		http.Error(w, fmt.Sprintf("index %d out of range [0..%d)", v.Index, addr.LEDCount()), http.StatusBadRequest)
		return
	}
	if err := addr.SetPixelRGB(v.Index, uint8(v.R), uint8(v.G), uint8(v.B)); err != nil {
		http.Error(w, "LED pixel failed: "+err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) ledAll(w http.ResponseWriter, r *http.Request) {
	addr, ok := g.h.LED().(hal.AddressableLED)
	if !ok {
		http.Error(w, "addressable led unsupported", http.StatusNotImplemented)
		return
	}
	var v struct {
		Colors [][3]int `json:"colors"`
	}
	if err := decodeBody(w, r, 32*1024, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(v.Colors) == 0 || len(v.Colors) > addr.LEDCount() {
		http.Error(w, fmt.Sprintf("expected 1..%d colors, got %d", addr.LEDCount(), len(v.Colors)), http.StatusBadRequest)
		return
	}
	colors := make([][3]uint8, len(v.Colors))
	for i, c := range v.Colors {
		if c[0] < 0 || c[0] > 255 || c[1] < 0 || c[1] > 255 || c[2] < 0 || c[2] > 255 {
			http.Error(w, "invalid RGB", http.StatusBadRequest)
			return
		}
		colors[i] = [3]uint8{uint8(c[0]), uint8(c[1]), uint8(c[2])}
	}
	if err := addr.SetAllRGB(colors); err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "expected") || strings.Contains(err.Error(), "range") {
			status = http.StatusBadRequest
		}
		http.Error(w, "LED all failed: "+err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) ledState(w http.ResponseWriter, r *http.Request) {
	var v struct {
		State string `json:"state"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := g.h.LED().SetState(v.State); err != nil {
		http.Error(w, "LED failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type ledInfoResponse struct {
	RGBAvailable     bool `json:"rgb_available"`
	PatternAvailable bool `json:"pattern_available"`
	Addressable      bool `json:"addressable"`
	LEDCount         int  `json:"led_count"`
}

func (g *Gateway) ledInfo(w http.ResponseWriter, r *http.Request) {
	led := g.h.LED()
	out := ledInfoResponse{
		RGBAvailable:     led.RGBAvailable(),
		PatternAvailable: led.PatternAvailable(),
	}
	if addr, ok := led.(hal.AddressableLED); ok {
		out.Addressable = true
		out.LEDCount = addr.LEDCount()
	}
	writeJSON(w, http.StatusOK, out)
}

func (g *Gateway) ledPattern(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Name *string `json:"name"`
		Data *string `json:"data"`
	}
	// Pattern data may be large; allow more than other endpoints.
	if err := decodeBody(w, r, 256*1024, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if v.Name != nil && v.Data != nil {
		http.Error(w, "provide either name or data, not both", http.StatusBadRequest)
		return
	}
	switch {
	case v.Data != nil:
		if !g.caps.Has(capability.FeatureLEDRGB) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		if err := g.h.LED().PlayPatternData(g.lifetime, *v.Data); err != nil {
			http.Error(w, "pattern failed: "+err.Error(), http.StatusBadRequest)
			return
		}
	case v.Name != nil:
		if !g.caps.Has(capability.FeatureLEDPatterns) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		if err := g.h.LED().PlayPattern(*v.Name); err != nil {
			http.Error(w, "pattern failed: "+err.Error(), http.StatusBadGateway)
			return
		}
	default:
		http.Error(w, "name or data required", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) ledStop(w http.ResponseWriter, r *http.Request) {
	if err := g.h.LED().Stop(); err != nil {
		http.Error(w, "LED failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- Audio ----------

func (g *Gateway) audioStreamInfo(w http.ResponseWriter, r *http.Request) {
	mc, ok := g.h.Audio().(hal.MultichannelAudioController)
	if !ok {
		http.Error(w, "multichannel stream info unsupported", http.StatusNotImplemented)
		return
	}
	writeJSON(w, http.StatusOK, mc.NativeStreamInfo())
}

func (g *Gateway) audioFormats(w http.ResponseWriter, r *http.Request) {
	a := g.h.Audio()
	if fc, ok := a.(hal.AudioFormatsController); ok {
		writeJSON(w, http.StatusOK, fc.AudioFormats())
		return
	}
	_, muteErr := a.IsMuted()
	_, mgOK := a.(hal.MicrophoneGainController)
	out := hal.AudioFormatCapabilities{
		PlaybackAvailable: g.caps.Has(capability.FeatureAudioPlay),
		CaptureAvailable:  g.caps.Has(capability.FeatureAudioCap),
		MuteAvailable:     !errors.Is(muteErr, hal.ErrUnsupported),
		MicGainAvailable:  mgOK,
	}
	if mc, ok := a.(hal.MultichannelAudioController); ok {
		info := mc.NativeStreamInfo()
		out.Multichannel = true
		out.AECReference = mc.AECReferenceAvailable()
		out.RawStreamInfo = &info
	}
	writeJSON(w, http.StatusOK, out)
}

func (g *Gateway) audioVolume(w http.ResponseWriter, r *http.Request) {
	vol, err := g.h.Audio().Volume()
	if err != nil {
		http.Error(w, "volume unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"volume": vol})
}

type micGainResponse struct {
	Min    int    `json:"min"`
	Max    int    `json:"max"`
	Gain   int    `json:"gain,omitempty"`
	Known  bool   `json:"known"`
	Source string `json:"source,omitempty"`
}

func (g *Gateway) audioMicGain(w http.ResponseWriter, r *http.Request) {
	if mgs, ok := g.h.Audio().(hal.MicrophoneGainStatusController); ok {
		st, err := mgs.MicrophoneGainState(r.Context())
		if errors.Is(err, hal.ErrUnsupported) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		if errors.Is(err, hal.ErrUnavailable) {
			http.Error(w, "unavailable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, micGainResponse{
			Min:    st.Min,
			Max:    st.Max,
			Gain:   st.Gain,
			Known:  st.Source == hal.MicGainHardware || st.Source == hal.MicGainCached,
			Source: string(st.Source),
		})
		return
	}
	mg, ok := g.h.Audio().(hal.MicrophoneGainController)
	if !ok {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	minGain, maxGain := mg.MicrophoneGainRange()
	if maxGain <= minGain {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	gain, err := mg.GetMicrophoneGain(r.Context())
	if errors.Is(err, hal.ErrUnsupported) {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	source := hal.MicGainUnknown
	if err == nil {
		source = hal.MicGainCached
	}
	writeJSON(w, http.StatusOK, micGainResponse{
		Min:    minGain,
		Max:    maxGain,
		Gain:   gain,
		Known:  err == nil,
		Source: string(source),
	})
}

func (g *Gateway) audioSetMicGain(w http.ResponseWriter, r *http.Request) {
	mg, ok := g.h.Audio().(hal.MicrophoneGainController)
	if !ok {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	var v struct {
		Gain *int `json:"gain"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if v.Gain == nil {
		http.Error(w, "gain is required", http.StatusBadRequest)
		return
	}
	if err := mg.SetMicrophoneGain(r.Context(), *v.Gain); err != nil {
		if errors.Is(err, hal.ErrUnsupported) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		if strings.Contains(err.Error(), "out of range") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "audio failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) audioSetVolume(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Volume int `json:"volume"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if v.Volume < 0 || v.Volume > 100 {
		http.Error(w, "volume must be 0..100", http.StatusBadRequest)
		return
	}
	if err := g.h.Audio().SetVolume(v.Volume); err != nil {
		http.Error(w, "audio failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) audioMute(w http.ResponseWriter, r *http.Request) {
	muted, err := g.h.Audio().IsMuted()
	if err != nil {
		if errors.Is(err, hal.ErrUnsupported) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		http.Error(w, "mute unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"muted": muted})
}

func (g *Gateway) audioSetMute(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Muted bool `json:"muted"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	ac := g.h.Audio()
	if err := ac.SetMuted(v.Muted); err != nil {
		switch {
		case errors.Is(err, hal.ErrUnsupported):
			http.Error(w, "unsupported", http.StatusNotImplemented)
		case errors.Is(err, hal.ErrUnavailable):
			http.Error(w, "mute unavailable: "+err.Error(), http.StatusServiceUnavailable)
		case errors.Is(err, hal.ErrMuteUnverified):
			http.Error(w, "mute verification failed: "+err.Error(), http.StatusBadGateway)
		default:
			http.Error(w, "audio failed: "+err.Error(), http.StatusInternalServerError)
		}
		return
	}
	actual, err := ac.IsMuted()
	if err != nil {
		if errors.Is(err, hal.ErrUnavailable) {
			http.Error(w, "mute readback unavailable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "mute readback failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	if actual != v.Muted {
		http.Error(w, fmt.Sprintf("mute mismatch: requested=%v actual=%v", v.Muted, actual), http.StatusBadGateway)
		return
	}
	if sc, ok := ac.(hal.MuteStatusController); ok {
		writeJSON(w, http.StatusOK, sc.MuteStatus())
		return
	}
	writeJSON(w, http.StatusOK, hal.MuteState{
		Muted:    actual,
		Known:    true,
		Hardware: true,
		Mode:     hal.MuteModeHardware,
	})
}

func (g *Gateway) audioChime(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Name string `json:"name"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := g.h.Audio().PlayChime(r.Context(), v.Name); err != nil {
		http.Error(w, "audio failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- Display ----------

func (g *Gateway) displayState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"available": g.h.Display().IsAvailable()})
}

func (g *Gateway) displayText(w http.ResponseWriter, r *http.Request) {
	if !g.h.Display().IsAvailable() {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	var v struct {
		Text string `json:"text"`
	}
	if err := decodeBody(w, r, 4096, &v); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(v.Text) > 256 {
		http.Error(w, "text too long", http.StatusBadRequest)
		return
	}
	if err := g.h.Display().SetText(v.Text); err != nil {
		http.Error(w, "display failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) displayClear(w http.ResponseWriter, r *http.Request) {
	if !g.h.Display().IsAvailable() {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	if err := g.h.Display().Clear(); err != nil {
		http.Error(w, "display failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- Input ----------

func (g *Gateway) inputMicMute(w http.ResponseWriter, r *http.Request) {
	if ms, ok := g.h.Input().(hal.MicMuteStateController); ok {
		muted, known := ms.MicMuteState()
		writeJSON(w, http.StatusOK, map[string]bool{
			"muted": muted,
			"known": known,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"muted": false,
		"known": false,
	})
}

// ---------- Events ----------

// wireEvent is the JSON form of a bus event on the wire.
type wireEvent struct {
	Type   string    `json:"type"`
	Source string    `json:"source"`
	Data   any       `json:"data,omitempty"`
	Time   time.Time `json:"time"`
}

// eventsStream publishes bus events as JSON lines until the client
// disconnects.
func (g *Gateway) eventsStream(w http.ResponseWriter, r *http.Request) {
	if g.eventBus == nil || g.lifetime.Err() != nil {
		http.Error(w, "events unavailable", http.StatusServiceUnavailable)
		return
	}
	g.streamMu.Lock()
	if g.streams >= g.opts.MaxStreams {
		g.streamMu.Unlock()
		http.Error(w, "too many event streams", http.StatusTooManyRequests)
		return
	}
	g.streams++
	g.streamMu.Unlock()
	defer func() {
		g.streamMu.Lock()
		g.streams--
		g.streamMu.Unlock()
	}()

	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(g.lifetime, cancel)
	defer stop()
	defer cancel()
	// Subscribe before committing headers or hello: hello means ready.
	sub, err := g.eventBus.Subscribe(ctx, 32)
	if err != nil {
		http.Error(w, "events unavailable", http.StatusServiceUnavailable)
		return
	}
	defer sub.Close()

	rc := http.NewResponseController(w)
	deadline := func() { _ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second)) }
	deadline()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, `{"type":"hello"}`+"\n"); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}
	// Idle subscribers have no write in progress. Do not leave an expired
	// deadline behind: only an actual write/flush interval is bounded.
	_ = rc.SetWriteDeadline(time.Time{})

	enc := json.NewEncoder(w)
	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				return
			}
			deadline()
			if err := enc.Encode(wireEvent{Type: ev.Type, Source: ev.Source, Data: ev.Data, Time: ev.Time}); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			_ = rc.SetWriteDeadline(time.Time{})
		case <-ctx.Done():
			return
		}
	}
}

// AttachBus wires the gateway to an event bus for /v1/events. Without a
// bus the events endpoint is unavailable. Must be called before Start.
func (g *Gateway) AttachBus(bus *events.Bus) {
	g.eventBus = bus
}
