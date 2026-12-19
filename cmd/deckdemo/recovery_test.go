package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MikeBirdTech/liberated-stream-deck/internal/streamdeck"
)

// statusLog records every device status the client reports. While err is set
// the controller refuses the report; accepted lists the ones it took.
type statusLog struct {
	mu       sync.Mutex
	statuses []deviceStatus
	accepted []string
	err      error
}

func (l *statusLog) report(_ context.Context, status deviceStatus) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.statuses = append(l.statuses, status)
	if l.err == nil {
		l.accepted = append(l.accepted, status.Device)
	}
	return l.err
}

func (l *statusLog) setErr(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
}

func (l *statusLog) acceptedDevices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.accepted...)
}

func (l *statusLog) devices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	devices := make([]string, 0, len(l.statuses))
	for _, status := range l.statuses {
		devices = append(devices, status.Device)
	}
	return devices
}

func (l *statusLog) first(device string) (deviceStatus, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, status := range l.statuses {
		if status.Device == device {
			return status, true
		}
	}
	return deviceStatus{}, false
}

// ioFailure is a failed transfer, as the device layer reports one.
type ioFailure string

func (e ioFailure) Error() string        { return string(e) }
func (e ioFailure) Is(target error) bool { return target == streamdeck.ErrIO }

// stuckDeck opens and identifies itself but rejects every write.
func stuckDeck() *fakeDemoDeck {
	deck := newFakeDemoDeck()
	deck.brightnessErr = ioFailure("I/O Timeout")
	return deck
}

// bridgeDemo is a minimal controller answer that selects bridge mode.
func bridgeDemo(brightness int) remoteDemo {
	demo := remoteDemo{Revision: 3, PollMS: 5000}
	demo.Presentation.Brightness = brightness
	demo.Key = &remoteKey{Index: 0, Label: "Volume", State: "ready", BG: "#55764A", FG: "#F6F5EE"}
	demo.Strip = &remoteStrip{Page: 0, Pages: 1, Title: "Audio", Lines: []string{"System volume 42%"}}
	return demo
}

// identitySource is a deck identity that a test can change mid-run.
type identitySource struct {
	mu sync.Mutex
	id string
}

func (s *identitySource) get() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id, nil
}

func (s *identitySource) set(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = id
}

func TestRunDemoRestsStuckDeckUntilItIsReplugged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	healthy := newFakeDemoDeck()
	healthy.onStripImage = cancel
	identity := &identitySource{id: "DevSrvsID:1"}
	var mu sync.Mutex
	opens := 0
	open := func() (demoDeck, error) {
		mu.Lock()
		defer mu.Unlock()
		opens++
		if id, _ := identity.get(); id == "DevSrvsID:1" {
			return stuckDeck(), nil
		}
		return healthy, nil
	}
	openCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return opens
	}
	statuses := &statusLog{}
	done := make(chan error, 1)
	go func() {
		done <- runDemo(ctx, &demoState{brightness: 50}, demoEnv{
			open:          open,
			retryInterval: time.Millisecond,
			identity:      identity.get,
			report:        statuses.report,
			stuckAfter:    3,
			restSchedule:  []time.Duration{time.Hour},
		})
	}()

	waitUntil(t, "stuck report", func() bool { _, ok := statuses.first(deviceStuck); return ok })
	stuck, _ := statuses.first(deviceStuck)
	if stuck.Failures != 3 || stuck.Detail != "restore brightness: I/O Timeout" {
		t.Fatalf("stuck report = %+v, want 3 failures and the write error", stuck)
	}
	// The rest must leave the deck alone: no open, so no write.
	time.Sleep(30 * time.Millisecond)
	if got := openCount(); got != 3 {
		t.Fatalf("opens during rest = %d, want the 3 that failed", got)
	}

	// A replug gives the deck a new identity, which ends the hour-long rest.
	identity.set("DevSrvsID:2")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDemo: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("rest did not end when the deck was replugged")
	}
	if len(healthy.brightnessCalls) != 1 || healthy.stripCount() != 1 {
		t.Fatalf("replugged deck was not restored: brightness=%v strips=%d", healthy.brightnessCalls, healthy.stripCount())
	}
	devices := statuses.devices()
	if devices[len(devices)-1] != deviceConnected {
		t.Fatalf("reported devices = %v, want the last to be connected", devices)
	}
}

func TestRunDemoRetriesBriefSetupFailuresWithoutResting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	healthy := newFakeDemoDeck()
	healthy.onStripImage = cancel
	// Two failures, an absent deck, two more failures: never three in a row.
	sequence := []func() (demoDeck, error){
		func() (demoDeck, error) { return stuckDeck(), nil },
		func() (demoDeck, error) { return stuckDeck(), nil },
		func() (demoDeck, error) { return nil, errors.New("device absent") },
		func() (demoDeck, error) { return stuckDeck(), nil },
		func() (demoDeck, error) { return stuckDeck(), nil },
		func() (demoDeck, error) { return healthy, nil },
	}
	opens := 0
	open := func() (demoDeck, error) {
		if opens >= len(sequence) {
			return nil, errors.New("unexpected extra open")
		}
		next := sequence[opens]
		opens++
		return next()
	}
	statuses := &statusLog{}
	err := runDemo(ctx, &demoState{brightness: 50}, demoEnv{
		open:          open,
		retryInterval: time.Millisecond,
		report:        statuses.report,
		stuckAfter:    3,
		restSchedule:  []time.Duration{time.Hour},
	})
	if err != nil {
		t.Fatalf("runDemo: %v", err)
	}
	if opens != len(sequence) {
		t.Fatalf("opens = %d, want %d", opens, len(sequence))
	}
	if _, rested := statuses.first(deviceStuck); rested {
		t.Fatalf("brief failures were reported as stuck: %v", statuses.devices())
	}
	if got := statuses.devices(); len(got) != 2 || got[0] != deviceUnavailable || got[1] != deviceConnected {
		t.Fatalf("reported devices = %v, want [unavailable connected]", got)
	}
}

func TestRunDemoDoesNotRestForSetupErrorsTheDeckDidNotCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The device layer refuses the request before anything reaches the deck.
	refused := func() (demoDeck, error) {
		deck := newFakeDemoDeck()
		deck.brightnessErr = errors.New("brightness 150 out of range 0..100")
		return deck, nil
	}
	healthy := newFakeDemoDeck()
	healthy.onStripImage = cancel
	const refusals = 8
	opens := 0
	open := func() (demoDeck, error) {
		opens++
		if opens <= refusals {
			return refused()
		}
		return healthy, nil
	}
	statuses := &statusLog{}
	done := make(chan error, 1)
	go func() {
		done <- runDemo(ctx, &demoState{brightness: 50}, demoEnv{
			open:          open,
			retryInterval: time.Millisecond,
			report:        statuses.report,
			stuckAfter:    3,
			restSchedule:  []time.Duration{time.Hour},
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDemo: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no working setup after 3s: reported devices = %v", statuses.devices())
	}
	if opens != refusals+1 {
		t.Fatalf("opens = %d, want %d retries and then the working setup", opens, refusals)
	}
	if got := statuses.devices(); len(got) != 1 || got[0] != deviceConnected {
		t.Fatalf("reported devices = %v, want only connected", got)
	}
}

func TestRunDemoHoldsControllerBrightnessAtDeviceMaximum(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deck := newFakeDemoDeck()
	deck.onStripImage = cancel
	open := func() (demoDeck, error) { return deck, nil }
	fetch := func(context.Context) (remoteDemo, error) { return bridgeDemo(150), nil }
	state := &demoState{brightness: 50}
	if err := runDemo(ctx, state, demoEnv{open: open, fetchDemo: fetch, retryInterval: time.Millisecond}); err != nil {
		t.Fatalf("runDemo: %v", err)
	}
	if len(deck.brightnessCalls) == 0 || deck.brightnessCalls[0] != 100 {
		t.Fatalf("brightness sent to the deck = %v, want 100 first", deck.brightnessCalls)
	}
}

func TestControllerBrightness(t *testing.T) {
	for _, test := range []struct{ requested, want int }{
		{requested: 0, want: 50},  // not set: keep the current level
		{requested: -5, want: 50}, // not a level: keep the current level
		{requested: 1, want: 1},
		{requested: 100, want: 100},
		{requested: 150, want: 100},
	} {
		for _, mode := range []string{"bridge", "rev1"} {
			demo := remoteDemo{}
			if mode == "bridge" {
				demo = bridgeDemo(0)
			}
			demo.Presentation.Brightness = test.requested
			state := &demoState{brightness: 50}
			if err := applyRemoteDemo(state, demo); err != nil {
				t.Fatalf("applyRemoteDemo: %v", err)
			}
			if state.brightness != test.want {
				t.Fatalf("%s brightness for a requested %d = %d, want %d", mode, test.requested, state.brightness, test.want)
			}
		}
	}
}

func TestRunDemoTreatsRejectedKeyWritesAsStuck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Brightness and the strip are accepted; every key image is rejected. In
	// bridge mode the keys are written by the scheduler, after restoreDemo.
	var mu sync.Mutex
	var decks []*fakeDemoDeck
	open := func() (demoDeck, error) {
		deck := newFakeDemoDeck()
		deck.keyImageErr = ioFailure("I/O Timeout")
		mu.Lock()
		decks = append(decks, deck)
		mu.Unlock()
		return deck, nil
	}
	statuses := &statusLog{}
	done := make(chan error, 1)
	go func() {
		done <- runDemo(ctx, &demoState{brightness: 50}, demoEnv{
			open:          open,
			fetchDemo:     func(context.Context) (remoteDemo, error) { return bridgeDemo(65), nil },
			retryInterval: time.Millisecond,
			report:        statuses.report,
			stuckAfter:    3,
			restSchedule:  []time.Duration{time.Hour},
		})
	}()

	waitUntil(t, "stuck report", func() bool { _, ok := statuses.first(deviceStuck); return ok })
	stuck, _ := statuses.first(deviceStuck)
	if stuck.Failures != 3 || !strings.HasPrefix(stuck.Detail, "render key ") || !strings.HasSuffix(stuck.Detail, ": I/O Timeout") {
		t.Fatalf("stuck report = %+v, want 3 failures and the key write error", stuck)
	}
	// The rest must leave the deck alone.
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	opened := len(decks)
	mu.Unlock()
	if opened != 3 {
		t.Fatalf("opens = %d, want the 3 that failed", opened)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDemo: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runDemo did not stop")
	}
	for _, device := range statuses.devices() {
		if device == deviceConnected {
			t.Fatalf("reported devices = %v: a deck that rejects key writes was reported as connected", statuses.devices())
		}
	}
}

func TestRunDemoRedeliversConnectedUntilControllerAcceptsIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deck := newFakeDemoDeck()
	open := func() (demoDeck, error) { return deck, nil }
	// The controller is down when the deck connects.
	statuses := &statusLog{err: errors.New("connection refused")}
	done := make(chan error, 1)
	go func() {
		done <- runDemo(ctx, &demoState{brightness: 50}, demoEnv{
			open:          open,
			retryInterval: time.Millisecond,
			report:        statuses.report,
			heartbeat:     10 * time.Millisecond,
		})
	}()

	// It stays down across several heartbeats; the deck stays connected.
	waitUntil(t, "connected retries", func() bool { return len(statuses.devices()) >= 3 })
	if got := statuses.acceptedDevices(); len(got) != 0 {
		t.Fatalf("accepted reports while the controller was down = %v", got)
	}
	statuses.setErr(nil)
	waitUntil(t, "connected report accepted", func() bool { return len(statuses.acceptedDevices()) == 1 })

	// Once accepted it is not sent again: the periodic GET is the heartbeat.
	attempts := len(statuses.devices())
	time.Sleep(50 * time.Millisecond)
	if got := len(statuses.devices()); got != attempts {
		t.Fatalf("connected was reported %d more times after it was accepted", got-attempts)
	}
	for _, device := range statuses.devices() {
		if device != deviceConnected {
			t.Fatalf("reported devices = %v, want only connected", statuses.devices())
		}
	}
	if deck.closeCalls != 0 {
		t.Fatal("the connection was dropped while the report was retried")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDemo: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runDemo did not stop")
	}
}

func TestRestStuckDeckFollowsScheduleAndProbes(t *testing.T) {
	env := demoEnv{
		retryInterval: time.Millisecond,
		restSchedule:  []time.Duration{20 * time.Millisecond, 60 * time.Millisecond},
	}.withDefaults()
	cause := errors.New("I/O Timeout")
	for _, test := range []struct {
		rests int
		want  time.Duration
	}{
		{rests: 0, want: 20 * time.Millisecond},
		{rests: 1, want: 60 * time.Millisecond},
		{rests: 7, want: 60 * time.Millisecond}, // the last entry repeats
	} {
		started := time.Now()
		outcome := restStuckDeck(context.Background(), env, &statusReporter{}, 5, test.rests, cause)
		if outcome != restElapsed {
			t.Fatalf("rests=%d outcome = %v, want restElapsed", test.rests, outcome)
		}
		if elapsed := time.Since(started); elapsed < test.want {
			t.Fatalf("rests=%d rested %s, want at least %s", test.rests, elapsed, test.want)
		}
	}
}

func TestRestStuckDeckStopsOnShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := demoEnv{retryInterval: time.Millisecond, restSchedule: []time.Duration{time.Hour}}.withDefaults()
	if outcome := restStuckDeck(ctx, env, &statusReporter{}, 5, 0, errors.New("I/O Timeout")); outcome != restInterrupted {
		t.Fatalf("outcome = %v, want restInterrupted", outcome)
	}
}

func TestRestStuckDeckRepeatsStatusOnHeartbeat(t *testing.T) {
	statuses := &statusLog{}
	env := demoEnv{
		retryInterval: time.Millisecond,
		restSchedule:  []time.Duration{80 * time.Millisecond},
		heartbeat:     20 * time.Millisecond,
	}.withDefaults()
	reporter := &statusReporter{report: statuses.report, heartbeat: env.heartbeat}
	restStuckDeck(context.Background(), env, reporter, 5, 0, errors.New("I/O Timeout"))
	got := statuses.devices()
	if len(got) < 2 || len(got) > 6 {
		t.Fatalf("stuck reports during an 80ms rest with a 20ms heartbeat = %d, want a handful", len(got))
	}
	for _, device := range got {
		if device != deviceStuck {
			t.Fatalf("reported devices = %v, want only stuck", got)
		}
	}
}

func TestStatusReporterSendsChangesAndHeartbeats(t *testing.T) {
	statuses := &statusLog{}
	reporter := &statusReporter{report: statuses.report, heartbeat: time.Hour}
	ctx := context.Background()

	reporter.update(ctx, deviceStatus{Device: deviceUnavailable})
	reporter.update(ctx, deviceStatus{Device: deviceUnavailable})
	reporter.update(ctx, deviceStatus{Device: deviceConnected})
	if got := statuses.devices(); len(got) != 2 || got[0] != deviceUnavailable || got[1] != deviceConnected {
		t.Fatalf("reports = %v, want one per change", got)
	}

	// An unchanged status repeats once the heartbeat has passed.
	reporter.attemptedAt = time.Now().Add(-2 * time.Hour)
	reporter.update(ctx, deviceStatus{Device: deviceConnected})
	if got := statuses.devices(); len(got) != 3 {
		t.Fatalf("reports after heartbeat = %v, want a repeat", got)
	}
}

func TestStatusReporterRetriesFailedDeliveryOnHeartbeatOnly(t *testing.T) {
	statuses := &statusLog{err: errors.New("status=404")}
	reporter := &statusReporter{report: statuses.report, heartbeat: time.Hour}
	ctx := context.Background()

	reporter.update(ctx, deviceStatus{Device: deviceStuck})
	reporter.update(ctx, deviceStatus{Device: deviceStuck})
	if got := statuses.devices(); len(got) != 1 {
		t.Fatalf("attempts against a failing controller = %d, want 1 until the heartbeat", len(got))
	}
	if !reporter.failing {
		t.Fatal("failed delivery was not remembered")
	}

	statuses.setErr(nil)
	reporter.attemptedAt = time.Now().Add(-2 * time.Hour)
	reporter.update(ctx, deviceStatus{Device: deviceStuck})
	if got := statuses.devices(); len(got) != 2 || reporter.failing {
		t.Fatalf("heartbeat retry: attempts=%d failing=%t, want 2 and recovered", len(got), reporter.failing)
	}
}

func TestStatusReporterWithoutControllerIsSilent(t *testing.T) {
	reporter := &statusReporter{}
	reporter.update(context.Background(), deviceStatus{Device: deviceStuck})
	reporter.redeliver(context.Background())()
}

func TestStatusReporterRedeliversOncePerHeartbeatUntilAccepted(t *testing.T) {
	statuses := &statusLog{}
	reporter := &statusReporter{report: statuses.report, heartbeat: 40 * time.Millisecond}
	ctx := context.Background()

	// The controller hears "stuck", then is down when the deck recovers.
	reporter.update(ctx, deviceStatus{Device: deviceStuck, Detail: "I/O Timeout", Failures: 5})
	statuses.setErr(errors.New("connection refused"))
	started := time.Now()
	reporter.update(ctx, deviceStatus{Device: deviceConnected})
	// A reconnect inside the heartbeat is not a second attempt.
	reporter.update(ctx, deviceStatus{Device: deviceConnected})
	if got := statuses.devices(); len(got) != 2 {
		t.Fatalf("attempts = %v, want stuck and one connected", got)
	}

	stop := reporter.redeliver(ctx)
	waitUntil(t, "first retry", func() bool { return len(statuses.devices()) >= 3 })
	if waited := time.Since(started); waited < reporter.heartbeat {
		t.Fatalf("retried after %s, want no sooner than the %s heartbeat", waited, reporter.heartbeat)
	}
	statuses.setErr(nil)
	waitUntil(t, "connected accepted", func() bool {
		got := statuses.acceptedDevices()
		return len(got) == 2 && got[1] == deviceConnected
	})
	stop()
	if reporter.delivered != deviceConnected || reporter.failing {
		t.Fatalf("after delivery: delivered=%q failing=%t", reporter.delivered, reporter.failing)
	}

	// Nothing is left to deliver, so there is nothing to retry.
	attempts := len(statuses.devices())
	stop = reporter.redeliver(ctx)
	time.Sleep(3 * reporter.heartbeat)
	stop()
	if got := len(statuses.devices()); got != attempts {
		t.Fatalf("an accepted status was sent %d more times", got-attempts)
	}
}

func TestStatusReporterRedeliverStopsWhenAsked(t *testing.T) {
	statuses := &statusLog{err: errors.New("connection refused")}
	reporter := &statusReporter{report: statuses.report, heartbeat: 5 * time.Millisecond}
	reporter.update(context.Background(), deviceStatus{Device: deviceConnected})

	stop := reporter.redeliver(context.Background())
	waitUntil(t, "a retry", func() bool { return len(statuses.devices()) >= 2 })
	stop()
	attempts := len(statuses.devices())
	time.Sleep(30 * time.Millisecond)
	if got := len(statuses.devices()); got != attempts {
		t.Fatalf("%d attempts after stop", got-attempts)
	}
}

func TestPostDeviceStatus(t *testing.T) {
	var got deviceStatus
	var method, path, contentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, contentType = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("decode status body %q: %v", body, err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	status := deviceStatus{Device: deviceStuck, Detail: "restore brightness: I/O Timeout", Failures: 5}
	if err := postDeviceStatus(context.Background(), server.Client(), statusURL(server.URL+"/deck"), status); err != nil {
		t.Fatalf("postDeviceStatus: %v", err)
	}
	if method != http.MethodPost || path != "/deck/status" || contentType != "application/json" {
		t.Fatalf("request = %s %s content-type=%q", method, path, contentType)
	}
	if got != status {
		t.Fatalf("body = %+v, want %+v", got, status)
	}
}

func TestPostDeviceStatusReportsControllerWithoutEndpoint(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	err := postDeviceStatus(context.Background(), server.Client(), server.URL+"/status", deviceStatus{Device: deviceConnected})
	if err == nil {
		t.Fatal("a 404 from the controller was treated as delivered")
	}
}

func TestStatusURL(t *testing.T) {
	if got := statusURL(""); got != "" {
		t.Fatalf("statusURL without a controller = %q, want empty", got)
	}
	if got := statusURL("http://127.0.0.1:1/deck"); got != "http://127.0.0.1:1/deck/status" {
		t.Fatalf("statusURL = %q", got)
	}
}
