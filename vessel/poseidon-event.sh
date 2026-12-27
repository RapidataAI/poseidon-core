#!/usr/bin/env bash
# poseidon-event <event> < event.json: a harness's canonical event (docs/design/harness-contract.md). Prints only a
# decision or what the model should read beside the call, and never fails its caller.
exec "${POSEIDON_BIN:-/opt/poseidon/bin}/poseidon-init" event "$@"
