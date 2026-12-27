# Chat channels: plugging in a chat platform

**A chat platform (Google Chat, Slack, Teams, Discord) is one feature module that does three
things through `pkg/moduleapi`: it claims its chat source (`Host.Channels()`), brings people's
turns in (`Host.Inbound()`), and offers the deployment's bot (`pkg/chatapi.Messenger`).** Core
and the other modules never import the platform; they see a source string, a `Channel` and a
`Messenger`.

## The three seams

| Seam | Direction | What the module does | Who calls it |
| --- | --- | --- | --- |
| `h.Channels().Claim(source, ch)` | agent → platform, inside a chat | implements `moduleapi.Channel`: `Reply`, `Notify`, `Link`, `AcceptsDashboard` for the chats whose `chats.source` is `source` | core: `/agent/chat/stream`, PR pings, the dashboard's send gate |
| `h.Inbound()` | platform → agent | its webhook turns one platform event into `Open`/`Host`, `Record`, `Deliver` | the module's own webhook handler |
| `h.Services().Offer(chatapi.MessengerService, m)` | Poseidon → a person or space, outside any chat | implements `chatapi.Messenger`: `DirectMessage`, `PostToSpace` | core's access-request DM, `mcp`'s change-set pings, a deployment's own modules |

A `Channel` speaks inside a conversation that already exists; a `Messenger` starts one with a
person or a space. A platform without DMs or spaces may claim a channel and offer no Messenger.

## Inbound: one event, one turn

The webhook verifies the platform's signature, then for one message:

1. `h.Users().ByIdentity(kind, workspace, senderID)` resolves the sender's linked account to a
   person; a sender nobody linked gets told how to link (draw a code in Settings › You, send `link <code>`)
   and no turn, and a `link <code>` message goes to `h.Users().RedeemLinkCode`.
2. `Open(ctx, origin, author)` with `author.ID` set, or `Host` when the turn should start or wake a vessel. `origin`
   is a `chatsession.Origin` whose `Source` is the claimed source and whose `Key` is the
   platform's own thread key (Slack `channel/thread_ts`, Teams `conversationId`), opaque to core.
3. `StoreFile` for each attachment while `FilesEnabled()`, then `Record(chat, text, files)`.
4. `Deliver(chat, WithFiles(prompt, files), files)` starts or wakes the vessel, or queues the turn.

The agent's replies come back through the claimed `Channel.Reply`, keyed by the same
`ChannelChat.ExternalKey`.

## The Messenger is a shared service

`chat.messenger` is a *shared* name in `ServicePoint` (`moduleapi.IsSharedService`): any
module may offer it, not only a module called `chat`, and any module may use it without listing
the offerer in `Requires` or `Uses`. Of the modules that offer it, the one listed first in the
gateway's module registry (`server.Options.Modules`) holds it: boot order, which `Requires` and
`Uses` move, plays no part, so a deployment picks its bot by where it lists the platform. The gateway
logs the holder at boot and the offers it ignored; a module whose offer is ignored still claims its
channel and serves its webhook, so two platforms can run side by side while a deployment moves from
one to the other.

Every `chatapi.Of` sender moves together: the holder gets every DM and space post. Space names are
per platform, so a sender's configured spaces must exist on the holder's allowlist.

A sender takes `chatapi.Of(h.Services())`, which looks the offer up on each message: it reaches the
platform whatever order the two modules boot in, and returns `chatapi.ErrOff` while none is on.
The shared name resolves only once Mount is over, even for a platform that booted first: wire
the sender in Provision, send from a handler or worker.

```go
func (module) Provision(ctx context.Context, h moduleapi.Host) error {
	bot := newSlackBot(h.Settings().String("SLACK_BOT_TOKEN"))
	h.Channels().Claim("slack", slackChannel{bot: bot})
	h.Services().Offer(chatapi.MessengerService, slackMessenger{bot: bot, allow: spaces})
	h.Webhook().Handle("/webhook/slack", &events{in: h.Inbound(), bot: bot})
	return nil
}
```

Senders write one shared markup (`*bold*`, `<url|label>` links), and a platform's Messenger translates it into its own (Slack shares it, Teams takes
Markdown). The Messenger gets one flat string, so escaping a chat title or prompt the text quotes is
the sender's job.

What a platform's Messenger must refuse, since its texts carry chat titles, prompts and tool calls:

- **`DirectMessage`** reaches only the account the platform's own directory verifies as holding
  `email` (Google Chat's `users/{email}`, a Slack or Teams workspace lookup); no verified match is
  an error, never a display-name or fuzzy match.
- **`PostToSpace`** posts only into spaces on the platform's own post allowlist, kept by the
  platform's id (Google Chat's is Settings › Chat spaces); `space` is that id or a display name
  matching exactly one allowlisted space, and anything else is an error.

## Testing a platform module

`moduletest.NewHost` fakes all three seams: `host.Channel(source)` returns the claimed channel, `Inbound()` records
opens, records and deliveries, and `Messages()` lists what the `Messenger` fake sent
(`WithMessenger` swaps it). A module that offers `chat.messenger` sees its own offer in
`host.Offered()`.
