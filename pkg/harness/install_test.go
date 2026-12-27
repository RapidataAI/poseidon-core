package harness

func init() {
	if err := Install(testPane, testPlainPane, testProtocol); err != nil {
		panic(err)
	}
}

func dialectOf(h Harness) paneDialect { return h.(paneHarness).dialect() }

const (
	testWrapperBin  = "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-cli-test.sh"
	testPlainBin    = "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-cli-plain.sh"
	testProtoBin    = "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-cli-proto.sh"
	testDeliverBin  = "poseidon-proto-deliver.sh"
	testPreInject   = "test-pre-inject\n"
	testInterrupted = "test-interrupted"
)

var (
	paneCaps = map[Capability]Support{
		Readiness: Fallback, Deliver: Fallback, Confirm: Fallback, Observe: Fallback,
		Transcript: Fallback, Resume: Native, Ask: Fallback, Configure: Native,
	}
	protocolCaps = map[Capability]Support{
		Readiness: Native, Deliver: Native, Confirm: Native, Observe: Fallback,
		Transcript: Fallback, Resume: Native, Ask: Fallback, Configure: Native,
	}
)

// testPane is a ❯-composer pane harness with every optional hook set, standing in for a module's.
var testPane = Pane(PaneSpec{
	Name:         "pane-test",
	Caps:         paneCaps,
	Wrapper:      testWrapperBin,
	ModelDefault: "${POSEIDON_MODEL:-test-1}",
	AgentRe:      "❯|bypass permissions",
	Composer:     ComposerFilter,
	Chips:        []string{"Pastedtext", "Truncatedtext"},
	ClearKey:     "C-c",
	KillKeys:     "C-u",
	Gate:         &PaneGate{Re: "Trust this folder\\?", Keys: "Down", Chosen: "❯ Yes, I trust this folder"},
	Approve:      func(s Session) string { return KeysScript(s, "1", "Enter") },
	Fork:         func(d Delivery) string { return "test-fork-mark " + ShQuote(d.ForkFrom) + "\n" },
	Rewind:       func(d Delivery) string { return "test-rewind-mark " + ShQuote(d.RewindAt) + "\n" },
})

// testPlainPane has no effort setting, no plan dialog and no Ctrl-C clear, and waits before each paste.
var testPlainPane = Pane(PaneSpec{
	Name:         "plain-test",
	Caps:         paneCaps,
	Wrapper:      testPlainBin,
	ModelDefault: "${POSEIDON_MODEL:-plain-1}",
	AgentRe:      "❯|· Read only",
	Composer:     ComposerFilter,
	Chips:        []string{"PastedContent"},
	KillKeys:     "C-u BSpace",
	NoEffort:     true,
	PreInject:    testPreInject,
	Interrupt:    func(s Session) string { return testInterrupted + " " + ShQuote(s.Key) },
})

// testProtocol is a protocol harness whose daemon takes the prompt and whose pane is revived.
var testProtocol = Protocol(ProtocolSpec{
	Name:         "proto-test",
	Caps:         protocolCaps,
	Wrapper:      testProtoBin,
	Deliver:      testDeliverBin,
	ModelDefault: "${POSEIDON_MODEL:-}",
	Ready:        "tmux has-session -t " + SessionTarget(BaseSession),
	Approve:      func(s Session) string { return KeysScript(s, "y", "Enter") },
	Revive:       true,
	Fork:         func(d Delivery) string { return "proto-fork " + ShQuote(d.ForkFrom) + " " + ShQuote(d.ForkAt) + "\n" },
})

func injectScript(s Session) string { return paneInjectScript(s, dialectOf(testPane)) }
