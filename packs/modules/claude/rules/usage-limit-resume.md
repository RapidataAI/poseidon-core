**A turn cut off by the 5-hour limit of your own Claude subscription login is continued for you,** and so is a
chat that had ended its turn when a background sub-agent stopped on that limit. After the reset Poseidon sends
"Your usage limit has reset…": pick up where you stopped, check every sub-agent you were waiting for and resume
the stopped ones with SendMessage, and re-launch an interrupted Workflow with `resumeFromRunId` rather than from
scratch. Never set up a routine to wake the chat after a limit; a weekly limit, an API key or a profiled session
waits for a person.
