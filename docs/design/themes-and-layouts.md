# Themes and layouts

A **theme** owns values: colours, shadows, fonts. A **layout** owns structure: what is on
screen, where, and how it responds to width. Core ships the themes in `CORE_THEMES` (`lib/theme.ts`), Tide's Paper and Charcoal
the defaults, and three layouts (`frontend/src/layouts/tide`): Tide, the default, Minimal, and Glass,
which only the Glass theme brings. A feature module adds more through `defineModule({ themes, layouts })`
(`frontend/src/modules/types.ts`). Any theme works with any layout, so each is built,
reviewed and switched without the other. Precedent: VS Code colour themes (token values
only) beside its workbench layout; CSS Zen Garden for how far values alone go.

`frontend/src/lib/themeContract.test.ts` enforces the CSS half of this from source.

## The contract

### A theme

1. **One rule per concern, `[data-theme="<id>"] { … }`, custom properties only** (plus
   `color-scheme`). The syntax palette may sit in a second rule with the same selector.
   The test fails on any other property in a theme block.
2. **It sets the whole palette**: every custom property `[data-theme="tide-dark"]` sets in
   `frontend/src/layouts/tide/tide.css` but `--radius` — surfaces, borders, text, brand and accents, statuses, agents,
   shadows. A token left out falls through to the light `:root` value; the test fails on it.
3. **Optional**: `--hl-*` (code blocks and diffs; without them the light or Dark+ palette follows the
   scheme), `--font-sans` / `--font-mono` (the Matrix theme's face), `--font-display` (the face of `type-display` and
   `type-title`; defaults to `--font-sans`), `--radius`. A face that respects the reader's
   pick reads `var(--font-sans-choice, <its own>)`. Sizes are not a theme's: text takes one of
   the eight `type-*` styles in `frontend/src/index.css`.
4. **It declares `scheme: 'light' | 'dark'`.** `applyTheme` (`lib/theme.ts`) writes it as
   `data-scheme` on `<html>` beside `data-theme`; Tailwind's `dark:` variant, `color-scheme`
   and the Dark+ code palette follow the scheme, never a theme's name.
5. **Its id is permanent and global**: it is the stored choice (`poseidon.theme`) and the
   `data-theme` value. Two modules may not share one.
6. **It may bring a layout** (`layout: '<id>'`) when its look needs structure too. While the
   theme is on, that layout renders in place of the reader's choice and may follow it
   (`useChosenLayout`); Settings › Look leaves it out. Glass (`layouts/tide`) draws the
   chosen Tide or Minimal frame as islands over a wallpaper, Tide for any other.

### A layout

1. **Colours and depth only through tokens**: the token utilities (`bg-surface-panel`,
   `text-text-muted`, `border-border-hairline`, `shadow-pop`, `rounded-lg`, `type-ui`) or
   `var(--token)` in its own CSS. A colour literal stays one colour under every theme.
2. **Never select on a theme.** No `[data-theme…]` selector, no theme name in code. Where
   light and dark need more than the tokens give, use `dark:`, `[data-scheme="dark"]`, or
   `useTheme().scheme` in TypeScript. The test fails on a `[data-theme` selector outside a
   theme block and on a theme-name comparison outside `lib/theme.ts`.
3. **It owns sizing, spacing, position and breakpoints.** A theme never sets them, so a
   layout can rely on its own geometry under every theme, phone widths included.
4. **It may let the theme through, never replace it.** Glass's layout (`layouts/tide/glass.css`)
   mixes the theme's own tokens with transparency and clears the parts' `bg-surface-*`
   fills under its root. It leaves the tokens themselves alone: pills, avatar rings and
   cut-outs draw text and edges in `--surface-app` / `--surface-panel` too.

### A layer

A decoration over whatever theme and layout are on (a module's, say) overrides a few
tokens at `:root[data-<layer>]` and `:root[data-<layer>][data-scheme="dark"]`: the `:root`
adds the specificity that beats any theme block. Its own art (confetti, a scene's set) may
use literal colours, because it is meant to look the same in every theme. It mounts as a
`ShellOverlay`, which core renders beside every layout.

## Layouts

- **A layout is everything under the router.** `LayoutHost` (`components/LayoutHost.tsx`)
  is the route element over every page and renders the chosen layout's `Component`, which
  puts `<Outlet />` where the current page goes, or its own element for a path it takes
  over (`useMatch`). The routes themselves (core's and the enabled modules') do not change.
- **Core keeps what no layout may drop**: the modules' `ShellOverlay`s render beside the
  layout. A layout that draws its own brand renders `shellSlot('BrandBadge')` and
  `shellSlot('AfterBrand')` (`modules/slots`) in it, or those badges stay away.
- **Reuse what fits**: `Sidebar`, `MobileTabBar`, `NavGroupMenu`, any page, `api/hooks`
  and the modules' `api.ts`. The Settings › Look › Frame switches (nav rail, sidebar)
  and the nav page choices shape Tide and Minimal; another layout reads them only if it wants
  them (`useChrome`, `useHiddenNavTabs`).

## Parts

A layout reaches inside core's pages only through `LayoutPartsProvider` (`lib/layoutParts.ts`),
set around its `<Outlet />`:

- **`ChatHeader`** replaces the conversation's header; it gets `ChatHeaderProps`
  (`components/chat/ChatHeader.tsx`), every control as a field that is absent where it doesn't
  apply, and may reuse `StatusPill`, `PinToViewButton`, `DrawerToggle` and `SideControls`. Its
  `stage` (Chat, Terminal and the modules' `stageTabs`) renders as `StageTabs`; in an `@container`
  narrower than 60rem only the icons show.
- **`transcript: 'document'`** reads each reply as prose under a byline; human turns stay
  right-aligned bubbles, as in every layout.
- **`chatList`** sets defaults for every `ChatList` on the page, the phone's full-screen one
  included: `compact` draws denser rows that name every owner.
- **`terminal`** paints the chat's terminal in a scene's colours (`components/chat/terminalScenes.ts`)
  straight onto the layout's own glass, without the scene's wallpaper or window; Settings ›
  Appearance hides the Terminal choice meanwhile. Glass passes its wallpaper's scene.
- **`glass`** says the parts sit on frosted glass. The layout's root then sets `--glass-wallpaper`,
  `--glass-opacity`, `--glass-blur`, `--glass-shade` and `--glass-tint`, and a part with a page of its own
  paints onto that glass instead of a white page, in the look the reader picks in the layout's options
  (Light glass, Clear glass or Ink).
  The islands' frost is a bitmap of the blurred wallpaper (`layouts/tide/frost.ts`), because a live
  `backdrop-filter` blurs again on every keystroke; it stands in only where a canvas has no filter (Safari) or the blur is under 8 px.
- **`drawer`** reshapes the chat's details panel: `Body` replaces its content on desktop and in
  the phone's sheet, composed from the sections `components/chat/ContextDrawer.tsx` exports and
  the actions in `components/chat/chatActions.ts`, so every control stays reachable; `title` names it; `fullHeight` docks it beside the header;
  `defaultOpen` opens it where the window is at least 1320px wide.

A layout that draws its own conversation header renders `chatSlot('ChatHeaderItem')` in it (the
`github` module's repo and branch), falling back to the vessel's name when no module fills it.
`Sidebar` takes a layout's `header`, `footer` and list as props and keeps its resize sash. For
CSS, core marks a few elements with `data-part` (`conversation`, `transcript`, `chat-row`, `chat-section`, `needs-you`,
`prompt`, `reply`, `drawer`, `drawer-head`, `hero-title`, `stage-tabs`, `mermaid`, `mermaid-comments`); a layout styles them under its own
root class, never under a theme. The Interface font's **Theme default** sets no choice, so a
theme's own `--font-sans` applies.

## Defaults

Core's Tide pair and Tide layout are `default: true`. A module may mark its own theme or
layout default too, and it wins: **System** resolves to the first enabled module default
of the OS's scheme, else Tide Paper or Charcoal, and its chip shows both halves; a reader
who never picked a layout gets the first enabled module default, else Tide. The Light and
Dark themes and the Classic layout are gone: a stored `light` or `dark` reads as its Tide
half (`readPref`), and a stored `default` layout renders the default like any other id
no one offers.

## Best effort

Theme and layout are chosen per device (`poseidon.theme`, `poseidon.layout`). A choice no
enabled module offers — switched off here, or a different deployment — renders the default
(System; the default layout) and stays stored, so it returns with its module. A layout that shows a
module's part checks `useModuleEnabled(id)` first and leaves the part out when it is off.
A settings block with `layout: '<id>'` is that layout's own option: it renders in a box under the
picker while the layout is drawn (`useDrawnLayouts`), and nowhere otherwise.

## Adding one

- **Theme**: a CSS file in the module holding the `[data-theme="<id>"]` block, imported from
  its `index.tsx`, and `themes: [{ id, label, swatch, scheme }]`. Storybook's theme toolbar
  lists every theme; check the stories in it.
- **Layout**: `layouts: [{ id, label, description, Component }]`. Run `npm run dev:mock`,
  pick it in Settings › Look, and switch themes over it.
