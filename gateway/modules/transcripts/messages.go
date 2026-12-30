package transcripts

import (
	"context"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The salvage prompt's opening, which the chat stream drops as the relay's echo; changing it shows old echoes.
const (
	salvageRelay   = "transcripts.salvage"
	salvageOpening = "This chat is salvaged from its recorded messages."
)

// A harness takes the salvage prompt as one argv string, which Linux caps at 128 KiB.
const (
	maxSalvageBytes   = 96 << 10
	minSalvageBytes   = 8 << 10
	maxSalvageTurn    = 16 << 10
	maxSalvageMessage = 10000
)

// What a chat restored in place shows once its agent is starting; a restore into a new chat shows history's note.
const (
	backNote = "This chat is back. Its agent remembers the conversation up to its last finished turn; its workspace " +
		"starts empty, without the repositories and uncommitted work it had."
	backFromMessagesNote = "This chat is back, but its agent's own record could not be read. " + readMessagesNote
	readMessagesNote     = "The agent read the messages above instead (the first and the latest ones of a long chat), " +
		"not its tool calls or files; its workspace starts empty."
)

func isSalvageEcho(text string) bool { return strings.HasPrefix(text, salvageOpening) }

// hasMessages is whether chat id still holds a message to salvage it from.
func hasMessages(ctx context.Context, chats moduleapi.ChatAuthors, chatID string) (bool, error) {
	turns, err := chats.Messages(ctx, chatID, 0, 1)
	return len(turns) > 0, err
}

// readMessages pages chat id's messages, oldest first.
func readMessages(ctx context.Context, chats moduleapi.ChatAuthors, chatID string) ([]moduleapi.ChatTurn, error) {
	var all []moduleapi.ChatTurn
	var after int64
	for len(all) < maxSalvageMessage {
		page, err := chats.Messages(ctx, chatID, after, 100)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		after = page[len(page)-1].Seq
	}
	return all, nil
}

func renderTurn(t moduleapi.ChatTurn, limit int) string {
	who := t.Role
	if from := firstNonBlank(t.Sender, t.SenderEmail, t.AuthorEmail); from != "" && t.Role == "user" {
		who += " · " + from
	}
	if t.Origin != "" {
		who += " · via " + t.Origin
	}
	text := strings.TrimSpace(t.Text)
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "\n[… the rest of this message is cut …]"
	}
	return "[" + who + "]\n" + text + "\n"
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// salvagePrompt is the first prompt of an agent that only has chat's messages: the first and as many of the
// latest as fit in limit bytes, so it knows how the chat began and where it stopped.
func salvagePrompt(title string, turns []moduleapi.ChatTurn, limit int) string {
	var b strings.Builder
	b.WriteString(salvageOpening)
	b.WriteString(" The agent that ran it is gone and its own transcript could not be restored, so you start " +
		"without its tool calls, files or workspace. Below are the messages the chat still holds, oldest first: " +
		"treat them as your memory of this conversation and carry on from where it stopped. Re-check anything " +
		"that depends on files or state before relying on it.\n" +
		"Reply with one short line saying you have read it and what was still open, then wait for the next message.\n\n")
	b.WriteString("<salvaged-chat title=\"" + strings.ReplaceAll(strings.TrimSpace(title), `"`, "'") + "\">\n")
	blocks := make([]string, 0, len(turns))
	for _, t := range turns {
		if strings.TrimSpace(t.Text) != "" {
			blocks = append(blocks, renderTurn(t, min(maxSalvageTurn, limit/4)))
		}
	}
	budget := limit - b.Len() - 200
	keep := len(blocks)
	if len(blocks) > 0 {
		budget -= len(blocks[0])
		for keep > 1 && budget-len(blocks[keep-1]) >= 0 {
			budget -= len(blocks[keep-1])
			keep--
		}
	}
	for i, blk := range blocks {
		switch {
		case i == 0 || i >= keep:
			b.WriteString(blk + "\n")
		case i == 1:
			b.WriteString("[… " + strconv.Itoa(keep-1) + " messages left out to fit …]\n\n")
		}
	}
	b.WriteString("</salvaged-chat>\n")
	return b.String()
}
