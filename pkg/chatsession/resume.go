package chatsession

// PromptSourceResume tags the prompt the operator queues into a session whose pod was lost mid-turn.
const PromptSourceResume = "resume"

// ResumePromptOpening opens that prompt; the gateway recognises its echo by it.
const ResumePromptOpening = "Your session's pod stopped before your last turn finished"

const resumeInstructions = "Pick the task up where this conversation left off: " +
	"check what you already did (git status, " +
	"open PRs, files on disk) before redoing any of it. If the work was already finished, say so in one line and stop."

// ResumePrompt is the whole prompt.
const ResumePrompt = ResumePromptOpening + ", and Poseidon restarted it from your disk. " + resumeInstructions

// ResumePromptMemory replaces it when the kernel OOM-killed the agent container, which happens at the
// container's own limit and also when the pods on its node together use too much.
const ResumePromptMemory = ResumePromptOpening + " because the kernel killed it for memory, " +
	"and Poseidon restarted it from your disk. " +
	"Either this session reached its own memory limit, or the node it shares with other sessions was full; " +
	"Poseidon cannot tell which. " +
	"If what you were running could have come near the limit, run it in smaller pieces. " +
	"Otherwise carry on as before, and make long jobs resumable. " +
	resumeInstructions

// ResumePromptNodeMemory replaces it when the node evicted the pod because the node was low on memory.
const ResumePromptNodeMemory = ResumePromptOpening +
	" because the node it shares with other sessions was low on memory, " +
	"and Poseidon restarted it from your disk. " +
	"That does not mean this session used too much, so carry on as before, and make long jobs resumable. " +
	resumeInstructions
