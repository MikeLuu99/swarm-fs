# swarm-file-system documentation

This directory contains the Starlight documentation site for swarm-file-system. The site
uses the Markdown and MDX files in `src/content/docs/`. The source guides under
the repository's `docs/` directory remain the detailed reference guides.

## Commands

Run these from the `website/` directory:

| Command | Action |
| --- | --- |
| `npm install` | Install dependencies. |
| `npm run dev` | Start the local dev server at `localhost:4321`. |
| `npm run build` | Build the static site to `dist/`. |
| `npm run preview` | Preview the production build locally. |

Use `astro dev --background` to run the dev server in the background. Manage it
with `astro dev status`, `astro dev logs`, and `astro dev stop`.

## Content

- Add pages as `.md` or `.mdx` files under `src/content/docs/`. File-based
  routing derives each page URL from its path.
- Pages that use Starlight components (`Card`, `CardGrid`, `LinkCard`, `Tabs`,
  `Aside`, and so on) must use the `.mdx` extension. They must also import the
  components.
- Plain Markdown pages can use Starlight's directive asides such as
  `:::note[...]` and `:::caution[...]`.
- Configure the sidebar, title, description, and edit links in
  `astro.config.mjs`. Starlight generates the `reference/` group from the files
  in `src/content/docs/reference/`.

## Deployment

GitHub Pages publishes the site at <https://mikeluu99.github.io/swarm-file-system/> from
the repository's `gh-pages` branch. After you change content, run this command
from the repository root:

```sh
bash scripts/deploy-docs.sh
```

The script builds the site and force-updates `gh-pages` with the generated
`dist/` files. It adds a `.nojekyll` marker. The marker stops Pages from skipping
the underscore-prefixed `_astro/` assets. GitHub Pages uses the branch as its
source. GitHub Actions is unavailable on this account while the account is locked
for billing.

See the [Starlight documentation](https://starlight.astro.build/) for authoring
and configuration details.
