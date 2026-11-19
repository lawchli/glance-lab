# Third-party notices

glance-lab as a whole is licensed under the GNU Affero General Public License v3.0 (`LICENSE`),
because it is a modified version of Glance. The components below keep their own licenses.

| Component | Where | License | Source |
|---|---|---|---|
| Glance | everything outside the glance-lab files listed in README | AGPL-3.0 | https://github.com/glanceapp/glance |
| Lucide icons | `internal/glance/static/icons/lucide/` | ISC (`LICENSE` in that folder) | https://lucide.dev |
| JetBrains Mono (shipped by Glance) | `internal/glance/static/fonts/` | SIL OFL 1.1 | https://github.com/JetBrains/JetBrainsMono |
| Fira Code, Latin subset | `extras/fonts/fira-code-*` | SIL OFL 1.1 (`extras/fonts/OFL-Fira-Code.txt`) | https://github.com/tonsky/FiraCode |
| IBM Plex Mono, Latin subset | `extras/fonts/ibm-plex-mono-*` | SIL OFL 1.1, Reserved Font Name "Plex" (`extras/fonts/OFL-IBM-Plex.txt`) | https://github.com/IBM/plex |
| Newsreader, Latin subset | `extras/fonts/newsreader-*` | SIL OFL 1.1 (`extras/fonts/OFL-Newsreader.txt`) | https://github.com/productiontype/Newsreader |
| Go modules (downloaded at build time, not in the repo) | `go.mod`, `go.sum` | BSD, MIT, Apache-2.0 | see each module |

## Theme palettes

The CSS themes in `extras/themes/` are written for glance-lab. Their colour choices follow public
palettes, credited here: Tokyo Night (enkia, MIT), Catppuccin (MIT), Gruvbox (morhetz, MIT),
Nord (Arctic Ice Studio, MIT), Solarized (Ethan Schoonover, MIT), GitHub Primer (MIT),
Starship (ISC) and Powerlevel10k (MIT) prompt styles, Typora's Newsprint and GitHub themes, and
the Monokai Pro palette (Monokai). No code from those projects is included. Product and theme
names are used only to describe the look.

The `high-contrast` theme follows the example dashboard in the unslop skill
(https://github.com/heydamir/unslop, CC BY 4.0).

## Tools called at runtime (not bundled)

`nvidia-smi`, `tmux`, the CodexBar CLI (`codexbar`) and the Antigravity CLI (`agy`) are invoked
if present; they are not part of this repository. `deploy/install.sh` downloads the CodexBar CLI
(MIT, https://github.com/steipete/CodexBar) from its GitHub releases at install time.
