package main

// Icons: the same program icons Rex shows on its tabs. Rex's API doesn't
// say which icon a tab has, but Rex.app carries them all (block-glyph-*),
// as black shapes it colors itself. On a Mac, rexs exports the ones it
// needs from the installed app, colored, into its cache; nothing of Rex's
// is shipped with rexs. They're drawn with kitty graphics placeholders,
// two cells wide. Without Rex.app, rows fall back to text glyphs.

import (
	"encoding/base64"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const rexIcons = "/Applications/Rex.app/Contents/Resources/SuperBlockIcons_SuperBlockIcons.bundle"

// iconColors are the colors icons are drawn in, by icon.
var iconColors = map[string]string{
	"claude": "#D97757", "codex": "#E8E8E8", "gemini": "#8AB4F8", "opencode": "#E8E8E8",
}

const iconDefault = "#9A9A9A"

// tileColors are the tiles Rex sets agents' icons on, as its sidebar does
// (Claude's orange is measured from Rex's), and the icon's color on each.
var tileColors = map[string][2]string{
	"claude": {"#E5683D", "#FFFFFF"}, "codex": {"#ECECF1", "#16161A"},
	"gemini": {"#3B6FE0", "#FFFFFF"}, "opencode": {"#2A2A31", "#E8E8E8"},
}

var tileDefault = [2]string{"#4A4D57", "#FFFFFF"}

// tileFor is the tile color for an icon, and the icon's color on it.
func tileFor(name string) (tile, ink string) {
	t, ok := tileColors[name]
	if !ok {
		t = tileDefault
	}
	return t[0], t[1]
}

// iconFor picks the icon Rex would show for a pane: its agent, else its
// foreground program, else the terminal.
func iconFor(app, process string) string {
	switch app {
	case "claude-code":
		return "claude"
	case "":
	default:
		return app
	}
	switch process {
	case "nvim":
		return "neovim"
	case "python", "python3":
		return "python"
	case "lazygit", "tig":
		return "git"
	case "":
		return "terminal"
	}
	return process
}

type iconSet struct {
	mu      sync.Mutex
	ok      bool            // Rex.app is here and we're in a terminal that draws images
	have    map[string]bool // glyphs Rex.app has
	files   map[string]string
	sent    map[uint32]bool
	pending []string
}

var icons = &iconSet{files: map[string]string{}, sent: map[uint32]bool{}}

// loadIcons finds out which glyphs Rex.app has. It's cheap: it reads the
// asset catalog's names once.
func (s *iconSet) load() {
	if runtime.GOOS != "darwin" || os.Getenv("REX_BLOCK") == "" || os.Getenv("REXS_ICONS") == "0" {
		return
	}
	if _, err := os.Stat(rexIcons); err != nil {
		return
	}
	s.ok = true
	s.have = map[string]bool{}
	for _, n := range strings.Fields(iconNames) {
		s.have[n] = true
	}
}

// iconNames are the glyphs Rex 1.0 ships that rexs asks for by program.
const iconNames = `amp bash bat brew btop bun claude codex copilot crush cursor docker droid emacs fish gemini
git go goose grok htop hx jj k9s kiro micro nano neovim node nushell ollama opencode pi python
redis ruby rust sqlite terminal top uv vim yazi zsh`

// cell returns the two cells that draw an icon, or "" when icons aren't
// available; the caller then uses text.
func (s *iconSet) cell(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ok {
		return ""
	}
	if !s.have[name] {
		name = "terminal"
	}
	color := iconColors[name]
	if color == "" {
		color = iconDefault
	}
	key := name + color
	id := iconID(key)
	if !s.sent[id] {
		file, ok := s.files[key]
		if !ok {
			file = s.export(name, color)
			s.files[key] = file
		}
		if file == "" {
			return ""
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return ""
		}
		s.pending = append(s.pending, transmit(id, data))
		s.sent[id] = true
	}
	r, g, b := id>>16&0xFF, id>>8&0xFF, id&0xFF
	// Kitty's Unicode placeholder: the color names the image; the first
	// cell carries row 0, column 0, and the next continues the row.
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm\U0010EEEE\u0305\u0305\U0010EEEE\x1b[39m", r, g, b)
}

// flush returns the image transmissions still to send, before drawing.
func (s *iconSet) flush() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := strings.Join(s.pending, "")
	s.pending = nil
	return out
}

func iconID(key string) uint32 {
	h := fnv.New32a()
	h.Write([]byte("rexs|" + key))
	id := h.Sum32() & 0xFFFFFF
	if id == 0 {
		id = 1
	}
	return id
}

// transmit sends a PNG as a virtual placement two cells wide, one tall.
func transmit(id uint32, png []byte) string {
	b64 := base64.StdEncoding.EncodeToString(png)
	var b strings.Builder
	for i := 0; i < len(b64); i += 4096 {
		end := min(i+4096, len(b64))
		more := 0
		if end < len(b64) {
			more = 1
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=T,f=100,U=1,i=%d,c=2,r=1,q=2,m=%d;%s\x1b\\", id, more, b64[i:end])
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d;%s\x1b\\", more, b64[i:end])
		}
	}
	return b.String()
}

// export draws a glyph from Rex.app in a color, centered in a 2:1 canvas
// (two terminal cells), and caches it. It returns the PNG's path, or "".
func (s *iconSet) export(name, color string) string { return exportIcon(name, color, 96, 48, 36) }

// squareIcon is a glyph alone on a square, for the Rune view, drawn in the
// color it takes on its tile: its path, or "" (the view draws a letter tile).
func squareIcon(name string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	if _, err := os.Stat(rexIcons); err != nil {
		return ""
	}
	if !strings.Contains(" "+strings.Join(strings.Fields(iconNames), " ")+" ", " "+name+" ") {
		return ""
	}
	_, ink := tileFor(name)
	return exportIcon(name, ink, 64, 64, 56)
}

func exportIcon(name, color string, W, H, S int) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	out := filepath.Join(dir, "rexs", "icons", fmt.Sprintf("%s-%s-%dx%d.png", name, strings.TrimPrefix(color, "#"), W, H))
	if _, err := os.Stat(out); err == nil {
		return out
	}
	if os.MkdirAll(filepath.Dir(out), 0o755) != nil {
		return ""
	}
	cmd := exec.Command("osascript", "-l", "JavaScript", "-", rexIcons, "block-glyph-"+name, color, out,
		fmt.Sprint(W), fmt.Sprint(H), fmt.Sprint(S))
	cmd.Stdin = strings.NewReader(exportJXA)
	if err := cmd.Run(); err != nil {
		return ""
	}
	if _, err := os.Stat(out); err != nil {
		return ""
	}
	return out
}

// exportJXA draws one glyph: W×H pixels, the glyph S pixels square in the
// middle, filled with the color.
const exportJXA = `
ObjC.import('AppKit');
function run(argv) {
  const [bundle, name, hex, out] = argv;
  const W = +argv[4], H = +argv[5], S = +argv[6];
  const img = $.NSBundle.bundleWithPath(bundle).imageForResource(name);
  if (!img || img.isNil()) throw new Error('no glyph ' + name);
  const rep = $.NSBitmapImageRep.alloc.initWithBitmapDataPlanesPixelsWidePixelsHighBitsPerSampleSamplesPerPixelHasAlphaIsPlanarColorSpaceNameBytesPerRowBitsPerPixel(null, W, H, 8, 4, true, false, $.NSDeviceRGBColorSpace, 0, 0);
  const ctx = $.NSGraphicsContext.graphicsContextWithBitmapImageRep(rep);
  $.NSGraphicsContext.saveGraphicsState;
  $.NSGraphicsContext.setCurrentContext(ctx);
  const sz = img.size;
  const scale = Math.min(S / sz.width, S / sz.height);
  const w = sz.width * scale, h = sz.height * scale;
  const rect = $.NSMakeRect((W - w) / 2, (H - h) / 2, w, h);
  img.drawInRectFromRectOperationFraction(rect, $.NSZeroRect, $.NSCompositingOperationSourceOver, 1.0);
  const n = parseInt(hex.slice(1), 16);
  $.NSColor.colorWithSRGBRedGreenBlueAlpha(((n >> 16) & 255) / 255, ((n >> 8) & 255) / 255, (n & 255) / 255, 1).set;
  $.NSRectFillUsingOperation($.NSMakeRect(0, 0, W, H), $.NSCompositingOperationSourceIn);
  $.NSGraphicsContext.restoreGraphicsState;
  rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $({})).writeToFileAtomically(out, true);
}
`
