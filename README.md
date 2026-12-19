# Rex Sessions

Every [Rex](https://www.superlogical.com/rex) session on this machine and on your other hosts, and what their agents are doing, one key away.

- **Sessions**, grouped by host, each with its project's colored badge, git branch, a dot for uncommitted changes, and its agents' state: a spinner while working, **Needs you** when one is waiting on you, a green dot when done.
- **Agents**, the ones that need you first, each with the same icon Rex shows on its tab, its task and how long since it last did something.
- **Peek & Reply.** Tap an agent to open it in place: its last lines, refreshed every second, a field to send it a message without leaving where you are, and Go to pane. It works for agents on your other hosts too. An agent waiting on a question is answered in its own pane, since a message ends with Enter and Enter could pick the question's default answer.
- **New worktree.** `+` (or `n`) makes a branch and a git worktree beside the project you're in, starts a session there and takes you to it. Outside git, it starts a session.
- **Other hosts** from `rex hosts`, scanned in parallel with a short timeout. Hosts that don't answer are listed as disconnected and left alone for five minutes, so a sleeping laptop doesn't slow the switcher.

On a Mac it opens as a slim float beside your pane, in your terminal's font and at your terminal's text size. On iPhone and iPad it opens as a tab.

## Install

```sh
brew install travelingflwr/tap/rex-sessions
```

This installs `rexs` and, on Apple Silicon Macs, `rexs-ui`, the view drawn with [Rune](https://github.com/anomalyco/rune). Elsewhere `rexs` draws a text view instead.

Then add **Switch Session…** to Rex, with a key. Copy `rexs.lua` into Rex's config folder:

```sh
cp "$(brew --prefix)/share/rex-sessions/rexs.lua" ~/.config/rex/
```

and add to `~/.config/rex/init.lua`:

```lua
pcall(function() require("rexs").setup{ key = "ctrl+a>z" } end)
```

Run `rex config reload`. Ctrl-A then Z opens it (Ctrl-A twice still sends Ctrl-A to the terminal), and it's in the command palette as **Switch Session…** on every device, iPhone included.

## Using it

| Key | |
|---|---|
| Tap, or ↵ | go to the session, or open the agent |
| ↑ ↓, j k | move |
| Tab | hop between sessions and agents |
| Space or → | open the selected agent |
| r | reply to the open agent |
| n or + | new worktree (or session) |
| Esc | out of a field, then out of a peek, then close |
| q | close |

## Settings

| | |
|---|---|
| `~/.config/rexs/ui` saying `text` | use the text view even where `rexs-ui` is installed |
| `REXS_SKIP_HOSTS=a,b` | hosts never to scan, by label |
| `REXS_ICONS=0` | text glyphs instead of Rex's icons in the text view |

## How it works

`rexs` reads every session through `rex do` (and `rex -S HOST do` for your hosts), checks each folder with git, and prints it all for `rexs-ui` to draw, every two seconds. Switching asks the Rex app you're using to select the session, tab or pane. The last scan is kept in your cache folder so the switcher paints at once when it opens.

Rex's API doesn't say which icon a tab has, but Rex.app carries the icons it draws. On a Mac, `rexs` draws the ones it needs from your installed Rex into its cache, in the colors Rex uses. Nothing of Rex's ships with Rex Sessions.

`rexs-ui` draws each frame on the GPU and sends it to the pane as a kitty-graphics image, so every change is a whole new picture through the terminal. It runs with reduced motion, and the spinner steps four times a second and rests while the pane isn't focused.

## Building

```sh
go build -o rexs .                                  # the command and text view
(cd ui && cargo build --release)                    # the Rune view, ui/target/release/rexs-ui
```

Put both on your PATH, side by side. `rexs-ui` builds against a pinned revision of Rune.

## License

MIT
