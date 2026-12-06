package model

import "testing"

func TestParseConnectCommand(t *testing.T) {
	raw := "inferlink connect \\\n  --server 'https://124.174.70.107/inferlink' \\\n  --token \"tw1.abc.6g6s4i8m1uzn.secret\" \\\n  --upstream http://127.0.0.1:8000 \\\n  --name local-vllm -d"
	req, err := ParseConnectCommand(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.Server != "https://124.174.70.107/inferlink" || req.Token != "tw1.abc.6g6s4i8m1uzn.secret" ||
		req.Upstream != "http://127.0.0.1:8000" || req.Name != "local-vllm" || !req.Daemon {
		t.Fatalf("unexpected parsed request: %+v", req)
	}
}

func TestInstanceHealthAndOverall(t *testing.T) {
	inst := InstanceStatus{
		ConnectID:      "6g6s4i8m1uzn",
		Running:        true,
		SessionsReady:  2,
		SessionsTarget: 2,
		UpstreamProbe:  &UpstreamProbe{State: "unreachable"},
	}
	if got := inst.Health(); got != HealthUpstreamWarn {
		t.Fatalf("health = %q, want %q", got, HealthUpstreamWarn)
	}
	snap := Snapshot{Instances: []InstanceStatus{inst}}
	if got := snap.OverallHealth(); got != HealthUpstreamWarn {
		t.Fatalf("overall = %q, want %q", got, HealthUpstreamWarn)
	}
}
