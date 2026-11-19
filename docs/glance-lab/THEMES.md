# Themes

glance-lab ships 12 themes in `extras/themes/`; `high-contrast` is the default. Viewers switch them from the palette button in the
page header (remembered in their browser), or preview one with `?theme=<slug>`.

| Slug | Name | Scheme | Inspired by |
|---|---|---|---|
| `high-contrast` | High contrast | dark | pure black, WCAG AAA text; after the example dashboard in the [unslop](https://github.com/heydamir/unslop) skill |
| `tokyo-night` | Tokyo Night | dark | enkia/tokyo-night-vscode-theme |
| `monokai-pro` | Monokai Pro | dark | Monokai Pro colour palette |
| `catppuccin-mocha` | Catppuccin Mocha | dark | catppuccin/catppuccin |
| `gruvbox-dark` | Gruvbox Retro | dark | morhetz/gruvbox |
| `nord` | Nord Polar | dark | nordtheme/nord |
| `starship-powerline` | Starship Powerline | dark | Starship's `tokyo-night` preset |
| `p10k-rainbow` | p10k Rainbow | dark | romkatv/powerlevel10k rainbow prompt |
| `typora-newsprint` | Typora Newsprint | light | Typora's Newsprint theme |
| `typora-github` | Typora GitHub | light | GitHub Primer light |
| `solarized-light` | Solarized Light | light | altercation/solarized |
| `catppuccin-latte` | Catppuccin Latte | light | catppuccin/catppuccin |

Themes are plain CSS in the assets folder, so editing or adding one needs no rebuild:

1. Copy a theme, e.g. `extras/themes/nord.css` → `extras/themes/mytheme.css`. Every rule is
   scoped with `:root[data-lab-theme="<slug>"]`; change the slug and the `--lab-*` colour variables.
2. Add an entry to `extras/themes/themes.json` (`slug`, `name`, `group`, `scheme` `dark`/`light`,
   `bg`, `card`, `accent` for the menu swatch, `desc`).
3. Reload the page. The manifest is re-read when it changes.

To ship fewer themes, delete entries from `themes.json` (and their CSS files); keep
`high-contrast`, which is the fallback.

Fonts used by some themes (Fira Code, IBM Plex Mono, Newsreader) are Latin subsets in
`extras/fonts/` under the SIL Open Font License; see `THIRD_PARTY_NOTICES.md`.
