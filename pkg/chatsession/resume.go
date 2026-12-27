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

// ResumePromptMemory replaces it when memory took the pod down, so the agent does not repeat what did.
const ResumePromptMemory = ResumePromptOpening + " because it ran out of memory, " +
	"and Poseidon restarted it from your disk. " +
	"Do not rerun the same heavy work unchanged: run one heavy process at a time, " +
	"read data in pieces and cap parallelism. " +
	resumeInstructions
