package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestImproveHeartbeatSource(t *testing.T) {
	var nilSrv *Server
	if nilSrv.ImproveHeartbeat() != nil {
		t.Fatal("a nil server reports no improve data")
	}
	s := &Server{}
	if s.ImproveHeartbeat() != nil {
		t.Fatal("with the loop off the heartbeat carries no improve block")
	}
	s.SetMeetingsImproveHeartbeat(func() *spoke.HeartbeatImprove { return &spoke.HeartbeatImprove{Open: 2} })
	if got := s.ImproveHeartbeat(); got == nil || got.Open != 2 {
		t.Fatalf("improve heartbeat = %+v", got)
	}
	s.SetMeetingsImproveHeartbeat(nil)
	if s.ImproveHeartbeat() != nil {
		t.Fatal("removing the source clears the block")
	}
}
