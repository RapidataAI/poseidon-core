# The org image with poseidon-platform at /opt/poseidon and core's module images beside it, as the pod sees them;
# for CI and local compose, never deployed.
FROM platform AS platform
FROM module-browser AS module-browser
FROM module-claude AS module-claude
FROM module-openrouter AS module-openrouter
FROM org
COPY --from=platform / /opt/poseidon/
COPY --from=module-browser / /opt/poseidon-modules/browser/
COPY --from=module-claude / /opt/poseidon-modules/claude/
COPY --from=module-openrouter / /opt/poseidon-modules/openrouter/
