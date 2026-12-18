package main

import (
	"runtime"
	"testing"
)

func TestGetBridgeStatusReportsPlatformAndZerosUnreachable(t *testing.T) {
	app := &App{
		bridgeURL: "http://127.0.0.1:1",
	}
	st := app.GetBridgeStatus()
	if st.Platform != runtime.GOOS {
		t.Fatalf("expected Platform %q, got %q", runtime.GOOS, st.Platform)
	}
	if st.HealthReachable {
		t.Fatalf("expected HealthReachable=false for unreachable bridge")
	}
	if st.ActiveLoops != 0 || st.WaitingLoops != 0 || st.PendingSyncCount != 0 || st.NeedsSyncPoll {
		t.Fatalf("expected zeroed background counts when bridge unreachable, got %+v", st)
	}
}

func TestRequestQuitWhenReusedBridgeUnreachableRevokesSafeLeaveMessage(t *testing.T) {
	app := &App{
		bridgeURL:  "http://127.0.0.1:1",
		ownsDaemon: false,
	}
	res := app.RequestQuit(false)
	if !res.WillQuit {
		t.Fatalf("expected WillQuit=true, got %+v", res)
	}
	if res.Message == "仅退出窗口，后台继续运行" {
		t.Fatalf("unexpected safe-leave claim when bridge unreachable: %+v", res)
	}
}
