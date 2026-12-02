package alerting

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// Ctrl-C interrupts urlopen; the KeyboardInterrupt is not a delivery
// failure (notify's "except Exception" does not catch it).
func TestInterruptCancelsTheRequest(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	go func() {
		time.Sleep(100 * time.Millisecond)
		errs.Interrupt()
	}()
	start := time.Now()
	if err := post(server.URL, []byte("x")); !errs.Is(err, errs.KeyboardInterrupt) || time.Since(start) > 5*time.Second {
		t.Fatal(err)
	}
}

func TestInterruptedPingStaysPendingWithoutWarning(t *testing.T) {
	_ = errs.TakeInterrupt()
	t.Cleanup(func() { _ = errs.TakeInterrupt() })
	errs.Interrupt()
	fakeSend(t, errs.TakeInterrupt())
	errOut := captureErr(t)
	c, _ := urlConfig(t, "https://hc-ping.com/uuid\n", 0o600)
	if Notify(c, "x", false) || errOut.Len() != 0 || !errs.InterruptPending() {
		t.Fatalf("%q pending=%v", errOut, errs.InterruptPending())
	}
}
