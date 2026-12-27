# Poseidon documentation

The site uses Astro Starlight. Run these commands from `website/` with Node 24.

```sh
npm ci
npm run check
npm run build
npx playwright install --only-shell chromium
npm run check:theme
npm run preview
```

Set `DOCS_BASE` to the same path for the build and the browser check. The preview includes the Pagefind search index.

## Engraving

- **Keep Poseidon recognizable.** Compose the homepage as one print. The figure, trident, vermilion sun and waves frame the open paper where the headline and actions sit. Keep the line of the waves continuous across the bottom. On phones the artwork moves below the actions.
- **Let the type carry the hierarchy.** Use upright display serif type on the homepage. Use Geist for instructions and Geist Mono for commands and marginal labels. Keep the warm paper, navy ink and vermilion accents legible in both reading modes.
- **Choose the composition for the task.** The cover introduces the product and offers local setup and team deployment. The walkthrough demonstrates a state change. Articles open with a small section engraving and leave the reading column to the text. Keep code selectable and give wide tables their own scrolling area.
- **Review a new direction in silhouette.** Hide the art and color. If the heading, navigation, reading order and interaction still match another proposal, treat the change as a variation. Keep the selected direction in the site.
- **Review on real pages.** Check the homepage, Quickstart, a long self-hosting title, a diagram and the glossary on desktop and a phone. Inspect the joins between art and paper, heading line breaks, text contrast and the distance to the first useful action.

The section illustrations in `src/assets/plates.webp` run left to right in three rows. Keep their order aligned with `PageTitle.astro`. A new article inherits its chapter from its directory. The browser check catches a missing engraving, layout overflow, obscured homepage actions and broken navigation or search. It cannot judge the quality of an illustration.

## Diagrams

Use `FlowPlate` in MDX for a three-stop route, or add `fork` for two branches from one origin. Each step supplies an engraving, a name and a short explanation. Use `paths` for return trips and alternative outcomes. Give every path its own direction and condition. Keep all essential meaning in the text so the diagram works before the images load.

The sheet in `src/assets/instruments.webp` follows the symbol order in `FlowPlate.astro`. Astro emits the diagram in the page HTML. The browser check visits every diagram page with scripting disabled. Update its route counts when adding a diagram.
