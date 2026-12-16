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
			body: `{"topic":{"id":"t1","status":"active","executorDeviceId":"dev_a","activeRound":2},"latestRun":{"id":"r2","round":2,"targetDevice":"dev_a","status":"stopping_old_device"},"commands":[{"id":"cmd_2","status":"awaiting_stop"}]}`,
			want: authorityRetryLater,
		},
		{
			name: "stop_unconfirmed",
			body: `{"topic":{"id":"t1","status":"active","executorDeviceId":"dev_a","activeRound":2},"latestRun":{"id":"r2","round":2,"targetDevice":"dev_a","status":"stop_unconfirmed"},"commands":[{"id":"cmd_2","status":"awaiting_stop"}]}`,
			want: authorityRetryLater,
		},
		{
			name: "awaiting_stop_cmd",
			body: `{"topic":{"id":"t1","status":"active","executorDeviceId":"dev_a","activeRound":2},"latestRun":{"id":"r2","round":2,"targetDevice":"dev_a","status":"queued"},"commands":[{"id":"cmd_2","status":"awaiting_stop"}]}`,
			want: authorityRetryLater,
		},
		{
			name: "queued_allowed",
			body: `{"topic":{"id":"t1","status":"active","executorDeviceId":"dev_a","activeRound":2},"latestRun":{"id":"r2","round":2,"targetDevice":"dev_a","status":"queued"},"commands":[{"id":"cmd_2","status":"queued"}]}`,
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
