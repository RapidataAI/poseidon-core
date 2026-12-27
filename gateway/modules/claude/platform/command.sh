#!/usr/bin/env bash
# A command of the claude module's image at the path the platform used to ship it at: images/platform installs this file
# under each name, for an operator, a settings.json or a person that still calls the old path.
cmd="${POSEIDON_MODULES_ROOT:-/opt/poseidon-modules}/claude/libexec/${0##*/}"
[[ -x "$cmd" ]] && exec "$cmd" "$@"
echo "poseidon: ${0##*/} ships in the claude module's image, which this vessel does not mount: is modules.claude enabled?" >&2
exit 127
