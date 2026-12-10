package dashboard

import (
	"testing"
	"time"
)

func TestWarnWebhookSignatureFailedThrottles(t *testing.T) {
	s := &Server{}
	t0 := time.Now()
	s.warnWebhookSignatureFailed("push", t0)
	first := s.webhookSigWarnAt
	s.warnWebhookSignatureFailed("push", t0.Add(time.Minute))
	if !s.webhookSigWarnAt.Equal(first) {
		t.Fatal("second failure inside the window must not re-warn")
	}
	s.warnWebhookSignatureFailed("push", t0.Add(githubWebhookSigWarnWindow))
	if s.webhookSigWarnAt.Equal(first) {
		t.Fatal("failure after the window must warn again")
	}
}
