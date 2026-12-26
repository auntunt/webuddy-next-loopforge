package companion

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
)

func TestRetestBe6d292VerifyExecutionAuthorityWaitsForStopConfirmation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(dir, "home"))
	cfg := DefaultConfig()
	cfg.ServerURL = "http://mock.local"
	cfg.APIToken = "tok"
	cfg.DeviceID = "dev_a"
	cfg.DeviceName = "设备 A"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	cases := []struct {
		name string
		body string
		want loopAuthority
	}{
		{
			name: "stopping_old_device",
			body: `{"workItem":{"id":"t1","status":"active","deliveryStage":"stopping_old_device","activeRound":2}}`,
			want: authorityRetryLater,
		},
		{
			name: "stop_unconfirmed",
			body: `{"workItem":{"id":"t1","status":"active","deliveryStage":"stop_unconfirmed","activeRound":2}}`,
			want: authorityRetryLater,
		},
		{
			name: "superseded_round",
			body: `{"workItem":{"id":"t1","status":"active","deliveryStage":"running","activeRound":3}}`,
			want: authorityRevoked,
		},
		{
			name: "active_allowed",
			body: `{"workItem":{"id":"t1","status":"active","deliveryStage":"running","activeRound":2}}`,
			want: authorityAllow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc.API().http.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return jsonResp(200, tc.body), nil
			})
			got, reason := svc.Loops.verifyExecutionAuthority(context.Background(), CollabLoopState{
				TopicID:   "t1",
				CommandID: "cmd_2",
				DeviceID:  "dev_a",
				Round:     2,
			})
			if got != tc.want {
				t.Fatalf("got authority=%v (reason=%q), want %v", got, reason, tc.want)
			}
		})
	}
}
