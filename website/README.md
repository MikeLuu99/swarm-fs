# swarm-file-system documentation

This directory contains the Starlight documentation site for swarm-file-system. The site
is built from the Markdown and MDX files in `src/content/docs/`; the source
guides under the repository's `docs/` directory remain the authoritative
in-depth references.

## Commands

Run these from the `website/` directory:

| Command | Action |
| --- | --- |
| `npm install` | Install dependencies. |
| `npm run dev` | Start the local dev server at `localhost:4321`. |
| `npm run build` | Build the static site to `dist/`. |
| `npm run preview` | Preview the production build locally. |

Use `astro dev --background` to run the dev server in the background, then
manage it with `astro dev status`, `astro dev logs`, and `astro dev stop`.

## Content

- Add pages as `.md` or `.mdx` files under `src/content/docs/`. File-based
  routing derives each page's URL from its path.
- Pages that use Starlight components (`Card`, `CardGrid`, `LinkCard`, `Tabs`,
  `Aside`, and so on) must use the `.mdx` extension and import the components.
- Plain Markdown pages can use Starlight's directive asides such as
  `:::note[...]` and `:::caution[...]`.
- Configure the sidebar, title, description, and edit links in
  `astro.config.mjs`. The `reference/` group is generated automatically from
  the files in `src/content/docs/reference/`.

## Deployment

The site is published at <https://mikeluu99.github.io/swarm-file-system/> from the
repository's `gh-pages` branch. After changing content, run from the repository
root:

```sh
bash scripts/deploy-docs.sh
```

The script builds the site and force-updates `gh-pages` with the generated
`dist/` files, including a `.nojekyll` marker so Pages does not skip the
underscore-prefixed `_astro/` assets. GitHub Pages uses the branch as its source
because GitHub Actions is unavailable on this account while it is locked for
billing.

See the [Starlight documentation](https://starlight.astro.build/) for authoring
and configuration details.
