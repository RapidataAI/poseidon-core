package moduleapi

import (
	"fmt"
	"slices"
)

// HostSeams are the parts of Host few modules need, each reaching into something core keeps for itself. A module names
// the ones it uses in Manifest.Seams, so a review sees them; a use it did not declare fails its tests, and the gateway logs it.
type HostSeams interface {
	// Work is core's record of tracked work, and its hooks.
	Work() WorkPoint
	// Channels is where a module claims the chat source it carries (ChannelPoint).
	Channels() ChannelPoint
	// Inbound brings a channel's turns into its chats and their vessels.
	Inbound() InboundPoint
	// Credentials adds the module's keys to the person's GET /api/user/credentials (CredentialsPoint).
	Credentials() CredentialsPoint
	// PackMCP lists the MCP servers packs ship, as poseidon-init renders them.
	PackMCP() PackMCPIndex
	// Secrets says which env vars a person's sessions get from their secrets, never a value.
	Secrets() SecretsResolver
	// Runners checks a write-run runner's token and dispatches and keeps alive its runs.
	Runners() Runners
	// VCSProvider is core's PR tracking and roster, as a version-control provider adapter uses them.
	VCSProvider() VCSProvider
	// Conversations starts and binds the vessels that only host a conversation.
	Conversations() ConversationPoint
	// Memory is each person's agent auto-memory (MemoryPoint).
	Memory() MemoryPoint
	// Person acts for one person outside a browser, through the gates their dashboard passes (PersonPoint).
	Person() PersonPoint
}

// Seam names one method of HostSeams in Manifest.Seams.
type Seam string

// The seams, by what a module that uses one does.
const (
	// SeamChannels: it carries a chat source of its own.
	SeamChannels Seam = "channels"
	// SeamInbound: it brings a channel's turns into chats.
	SeamInbound Seam = "inbound"
	// SeamConversations: it starts vessels that only host a conversation.
	SeamConversations Seam = "conversations"
	// SeamMemory: it reads or writes people's auto-memory.
	SeamMemory Seam = "memory"
	// SeamPackMCP: it lists the MCP servers packs ship.
	SeamPackMCP Seam = "pack-mcp"
	// SeamRunners: it checks and keeps alive write runs.
	SeamRunners Seam = "runners"
	// SeamSecrets: it asks which env vars a person's secrets set.
	SeamSecrets Seam = "secrets"
	// SeamPerson: it acts for a person outside a browser.
	SeamPerson Seam = "person"
	// SeamWork: it tracks work or adds to its record.
	SeamWork Seam = "work"
	// SeamCredentials: it adds its keys to a person's credential status.
	SeamCredentials Seam = "credentials-overlay"
	// SeamVCSProvider: it is a version-control provider, or acts through core's PR tracking.
	SeamVCSProvider Seam = "vcs-provider"
)

var seams = []Seam{SeamChannels, SeamInbound, SeamConversations, SeamMemory, SeamPackMCP, SeamRunners, SeamSecrets, SeamPerson, SeamWork, SeamCredentials, SeamVCSProvider}

func checkSeams(used []Seam) error {
	for i, s := range used {
		if !slices.Contains(seams, s) || slices.Contains(used[:i], s) {
			return fmt.Errorf("seam %q is unknown or listed twice", s)
		}
	}
	return nil
}

// CheckSeam is the error a use of s is when the manifest does not declare it.
func (m Manifest) CheckSeam(s Seam) error {
	if slices.Contains(m.Seams, s) {
		return nil
	}
	return fmt.Errorf("module %s uses the %s seam, which its Manifest.Seams does not declare", m.ID, s)
}
