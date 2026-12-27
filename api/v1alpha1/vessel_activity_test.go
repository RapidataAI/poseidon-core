/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package v1alpha1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// vesselWith is a vessel whose own chat is "own", with chats recorded as given.
func vesselWith(chats map[string]VesselChat) *Vessel {
	return &Vessel{Spec: VesselSpec{Chat: "own", Prompt: "hi"}, Status: VesselStatus{Chats: chats}}
}

func TestChatAddressing(t *testing.T) {
	v := vesselWith(map[string]VesselChat{"cht_a": {Session: "cht_a"}})
	tests := []struct {
		name     string
		pane     string
		wantChat string
		wantOK   bool
	}{
		{"the base pane is the vessel's own chat, recorded or not", "", "own", true},
		{"a registered pane is its chat", "cht_a", "cht_a", true},
		{"a pane no chat runs in", "cht_b", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := v.ChatOfSession(tt.pane)
			if got != tt.wantChat || ok != tt.wantOK {
				t.Fatalf("ChatOfSession(%q) = %q, %v; want %q, %v", tt.pane, got, ok, tt.wantChat, tt.wantOK)
			}
		})
	}
	now := metav1.Now()
	v.SetActivity("cht_b", VesselActivityBusy, now)
	if _, ok := v.Status.Chats["cht_b"]; ok {
		t.Fatal("a chat that was never opened came into being by a write")
	}
	v.SetActivity("own", VesselActivityBusy, now)
	if v.Status.Chats["own"].Activity != VesselActivityBusy || v.Status.Chats["own"].Session != "" {
		t.Fatalf("own chat = %+v, want busy on the base pane", v.Status.Chats["own"])
	}
	if (&Vessel{}).UpdateChat("", func(*VesselChat) bool { return true }) {
		t.Fatal("a vessel with no own chat recorded a chat with no id")
	}
}

func TestChatLiveness(t *testing.T) {
	now := metav1.Now()
	ago := func(d time.Duration) *metav1.Time {
		at := metav1.NewTime(now.Add(-d))
		return &at
	}
	tests := []struct {
		name          string
		chats         map[string]VesselChat
		prompts       []QueuedPrompt
		chat          string
		wantInFlight  bool
		wantAnyBusy   bool
		wantWaitingOn string
	}{
		{"a busy sibling is not the own chat's turn", map[string]VesselChat{"cht_a": {Session: "cht_a", Activity: VesselActivityBusy}}, nil, "own", false, true, ""},
		{"the busy chat itself", map[string]VesselChat{"cht_a": {Session: "cht_a", Activity: VesselActivityBusy}}, nil, "cht_a", true, true, ""},
		{"a prompt queued for the chat's pane", map[string]VesselChat{"cht_a": {Session: "cht_a"}}, []QueuedPrompt{{SessionKey: "cht_a"}}, "cht_a", true, false, ""},
		{"a prompt queued for the base pane is the own chat's", nil, []QueuedPrompt{{SessionKey: ""}}, "own", true, false, ""},
		{"waiting on the user", map[string]VesselChat{"own": {Activity: VesselActivityWaiting, WaitingReason: "which db?"}}, nil, "own", true, false, "own"},
		{"background work keeps a turn live", map[string]VesselChat{"own": {BackgroundTasks: 1}}, nil, "own", true, true, ""},
		{"an ended chat counts for nothing", map[string]VesselChat{"cht_a": {Session: "cht_a", Activity: VesselActivityBusy, End: true}}, nil, "cht_a", false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := vesselWith(tt.chats)
			v.Status.PendingPrompts = tt.prompts
			if got := v.ChatTurnInFlight(tt.chat); got != tt.wantInFlight {
				t.Errorf("ChatTurnInFlight(%q) = %v, want %v", tt.chat, got, tt.wantInFlight)
			}
			if got := v.Status.AnyBusy(); got != tt.wantAnyBusy {
				t.Errorf("AnyBusy = %v, want %v", got, tt.wantAnyBusy)
			}
			if id, _, _ := v.AnyWaiting(); id != tt.wantWaitingOn {
				t.Errorf("AnyWaiting = %q, want %q", id, tt.wantWaitingOn)
			}
		})
	}

	t.Run("sweeps age out stale turns and counts, never a wait", func(t *testing.T) {
		v := vesselWith(map[string]VesselChat{
			"own":    {Activity: VesselActivityBusy, LastActive: ago(20 * time.Minute), Subagents: 2},
			"cht_a":  {Session: "cht_a", Activity: VesselActivityBusy, LastActive: ago(time.Minute)},
			"cht_w":  {Session: "cht_w", Activity: VesselActivityWaiting, LastActive: ago(time.Hour)},
			"cht_bg": {Session: "cht_bg", BackgroundTasks: 1, LastActive: ago(BackgroundTaskHold + time.Minute)},
		})
		if !v.Status.SweepStaleBusy(15*time.Minute, now) {
			t.Fatal("sweep reported no change")
		}
		c := v.Status.Chats
		if c["own"].Activity != VesselActivityIdle || c["own"].Subagents != 0 || c["cht_a"].Activity != VesselActivityBusy ||
			c["cht_w"].Activity != VesselActivityWaiting || c["cht_bg"].BackgroundTasks != 0 {
			t.Fatalf("after sweep: %+v", c)
		}
		if hb := v.Status.LastBusyHeartbeat(); hb == nil || !hb.Equal(ago(time.Minute)) {
			t.Fatalf("LastBusyHeartbeat = %v, want the live chat's", hb)
		}
		v.Status.ClearBusyActivity(now)
		if v.Status.AnyBusy() || v.Status.Chats["cht_w"].WaitingReason != "" {
			t.Fatalf("after clear: %+v", v.Status.Chats)
		}
	})

	t.Run("a lost pod resumes live chats and an opening prompt that never ended a turn", func(t *testing.T) {
		v := vesselWith(map[string]VesselChat{"cht_a": {Session: "cht_a", Activity: VesselActivityBusy}})
		if got := v.InterruptedChats(); len(got) != 2 || got[0] != "cht_a" || got[1] != "own" {
			t.Fatalf("InterruptedChats = %v, want [cht_a own]", got)
		}
		v.SetTurnEnd("own", VesselTurnCompleted, "", now)
		if got := v.InterruptedChats(); len(got) != 1 {
			t.Fatalf("InterruptedChats = %v, want only the busy chat", got)
		}
	})
}

// A changed or cleared limit drops a chat's scheduled resume; the same limit reported again keeps it.
func TestSetLimitDropsTheResume(t *testing.T) {
	at := metav1.Now()
	for _, tc := range []struct {
		from, to string
		kept     bool
	}{
		{"rate_limit", "rate_limit", true},
		{"rate_limit", "billing_error", false},
		{"rate_limit", "", false},
		{"", "", false},
	} {
		v := &Vessel{Spec: VesselSpec{Chat: "own"}, Status: VesselStatus{Chats: map[string]VesselChat{
			"own": {Limit: tc.from, LimitResumeAt: &at}}}}
		v.SetLimit("own", tc.to)
		if kept := v.Status.Chats["own"].LimitResumeAt != nil; kept != tc.kept {
			t.Errorf("%q → %q: resume kept = %v, want %v", tc.from, tc.to, kept, tc.kept)
		}
	}
}
