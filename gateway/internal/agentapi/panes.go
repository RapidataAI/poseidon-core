package agentapi

import "errors"

// errNoChatInPane is a hook from a pane no chat on the vessel runs in.
var errNoChatInPane = errors.New("no chat runs in this pane")
