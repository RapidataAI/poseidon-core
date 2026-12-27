package server

import "testing"

// Core's sources join the Inbox before modules provision, and nothing joins after.
func TestInboxSealsAfterProvision(t *testing.T) {
	calls := mainCalls(t)
	reg, provision, seal := calls["newInboxRegistry"], calls["modules.Provision"], calls["inboxSources.Seal"]
	if reg == 0 || provision == 0 || seal == 0 || reg > provision || seal < provision {
		t.Fatalf("newInboxRegistry (line %d) must precede modules.Provision (line %d), and inboxSources.Seal (line %d) follow it",
			reg, provision, seal)
	}
}
