//! Rex Sessions, drawn by Rune: every session on this machine and on your other hosts as a
//! "space" (Herdr's word) with its branch and what its agents are doing, then the agents, the
//! ones that need you first. The data comes from `rexs list --json` every two seconds.
//!
//! A tap on a session goes there and closes. A tap on an agent opens it: its last lines,
//! refreshed every second, a field to send it a message without leaving, and Go to pane.
//! Keys: ↑↓ or j k move, Enter goes, Space or → opens an agent, r replies, Tab hops between
//! the halves, 1–9 go to that agent's pane, n or + starts a worktree (or a session, outside
//! git), Esc backs out, q closes.

use std::collections::HashMap;
use std::process::Command;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc;
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

use rune::{Color, Cx, El, Icon, Key, KeyEvent, Pixels, ScrollSpec, TextEdit, TextStyle, col, el, icon, row, text, text_input};
use serde_json::Value;

fn c(hex: &str) -> Color { rune::color::hex(hex).expect("a colour") }

const LINE: &str = "#ffffff14";
const HOVER: &str = "#ffffff0d";
const HERE: &str = "#ffffff12";
const SEL: &str = "#7fa6f826";
const SEL_EDGE: &str = "#7fa6f8";
const CARD: &str = "#00000038";
const TEXT: &str = "#ececf1";
const DIM: &str = "#8b8b96";
const FAINT: &str = "#5d5d66";
const AMBER: &str = "#e8b465";
const AMBER_BG: &str = "#3b2e17";
const BLUE: &str = "#7fa6f8";
const GREEN: &str = "#74c98d";
const TAN: &str = "#d3b98a";
const RED: &str = "#ef7d7d";
const RED_BG: &str = "#3a1c1c";
const GREEN_BG: &str = "#1b3324";
const BLUE_BG: &str = "#1d2840";
const PURPLE: &str = "#b79cf2";
const PURPLE_BG: &str = "#2a2140";

/// A pull request: two branch ends and the arrow back into the base.
static PR_ICON: Icon = Icon { name: "rexs-pr", view: 16.0, body: r#"<g fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><circle cx="4" cy="3.5" r="1.8"/><circle cx="4" cy="12.5" r="1.8"/><path d="M4 5.3v5.4"/><circle cx="12" cy="12.5" r="1.8"/><path d="M12 10.7V6.5a2 2 0 0 0-2-2H7.5"/><path d="M9 3 7.5 4.5 9 6"/></g>"# };
/// Merged: a branch curving back into the line it came from.
static MERGED_ICON: Icon = Icon { name: "rexs-merged", view: 16.0, body: r#"<g fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><circle cx="4" cy="3.5" r="1.8"/><circle cx="4" cy="12.5" r="1.8"/><path d="M4 5.3v5.4"/><circle cx="12" cy="9" r="1.8"/><path d="M4 5.3c0 2.4 2.2 3.7 6.2 3.7"/></g>"# };
static CHECK_ICON: Icon = Icon { name: "rexs-check", view: 16.0, body: r#"<path d="M3.5 8.5 6.5 11.5 12.5 4.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>"# };
static CROSS_ICON: Icon = Icon { name: "rexs-cross", view: 16.0, body: r#"<path d="M4.5 4.5l7 7M11.5 4.5l-7 7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/>"# };

/// Badge colours, picked by the space's name.
const BADGES: [&str; 8] = ["#3f9f8f", "#d9774b", "#5c7fd6", "#4f9a5d", "#8a6ad6", "#b8576b", "#3a8bb0", "#b08a35"];

/// Keys for the view itself while no field is being typed in. The host sends keys here
/// instead of to Rune when `NAV_ON` is set.
pub static NAV_ON: AtomicBool = AtomicBool::new(true);
/// Set while the sessions view is the one running.
pub static ACTIVE: AtomicBool = AtomicBool::new(false);
pub static NAV_KEYS: Mutex<Vec<KeyEvent>> = Mutex::new(Vec::new());

/// What the background threads send back.
pub enum Msg {
    List(String),
    Peek(String, String),
    /// A command finished: what it was, and its error if it failed.
    Done(&'static str, Result<(), String>),
}

static TX: OnceLock<Mutex<mpsc::Sender<Msg>>> = OnceLock::new();
/// The agent being peeked at: block and host ("" here).
static PEEK: Mutex<Option<(String, String)>> = Mutex::new(None);

fn send(m: Msg) { if let Some(tx) = TX.get() { let _ = tx.lock().unwrap().send(m); } }

#[derive(Clone, Default, PartialEq)]
pub struct Space { session: String, window: String, name: String, root: String, branch: String, dirty: bool, state: String, here: bool, pr: Option<Pr> }

/// A session's pull request, as `rexs` judged it: state is one verdict, the most pressing.
#[derive(Clone, Default, PartialEq)]
pub struct Pr { number: i64, state: String, title: String }

#[derive(Clone, Default, PartialEq)]
pub struct Worktree { project: String, path: String, branch: String }

#[derive(Clone, Default, PartialEq)]
pub struct Remote { label: String, icon: String, spaces: Vec<Space> }

#[derive(Clone, Default, PartialEq)]
pub struct Agent { block: String, session: String, window: String, group: String, name: String, icon_png: String, tile: String, app: String, state: String, msg: String, age: String, host: String }

/// One thing the keyboard can land on.
#[derive(Clone, PartialEq)]
enum Item {
    Space(String, Space), // host ("" here), space
    Worktree(Worktree),
    Agent(Agent),
}

impl Item {
    fn key(&self) -> String {
        match self {
            Item::Space(h, s) => format!("s:{h}:{}", s.session),
            Item::Worktree(w) => format!("w:{}", w.path),
            Item::Agent(a) => i_key(a),
        }
    }
}

fn i_key(a: &Agent) -> String { format!("a:{}:{}", a.host, a.block) }

#[derive(Default)]
pub struct Nav {
    host: String,
    spaces: Vec<Space>,
    worktrees: Vec<Worktree>,
    remotes: Vec<Remote>,
    down: Vec<String>,
    agents: Vec<Agent>,
    icons: HashMap<String, Pixels>,
    loaded: bool,
    err: String,
    /// The keyboard's place (an item key), once a key has been pressed.
    sel: Option<String>,
    /// The agent opened for a peek (its item key), what it shows, and the reply being typed.
    peek: Option<String>,
    peek_text: String,
    reply: TextEdit,
    /// The new worktree (or session) field, when open.
    new_open: bool,
    new_name: TextEdit,
    /// A word about the last thing done, and when.
    note: String,
    note_at: Option<Instant>,
    busy: bool,
    spin: f32,
    spun: Option<Instant>,
    /// The pane isn't the one in use (a focus report said so): the spinner rests.
    away: bool,
}

pub fn describe(n: &Nav) -> String {
    format!("spaces={} remotes={} agents={} sel={:?} peek={:?} new={} reply_focus={} note={:?}",
        n.spaces.len(), n.remotes.len(), n.agents.len(), n.sel, n.peek, n.new_open, n.reply.focused, n.note)
}

fn s(v: &Value, k: &str) -> String { v.get(k).and_then(Value::as_str).unwrap_or_default().to_string() }
fn b(v: &Value, k: &str) -> bool { v.get(k).and_then(Value::as_bool).unwrap_or(false) }

fn space_of(x: &Value) -> Space {
    let pr = x.get("pr").filter(|p| p.is_object()).map(|p| Pr {
        number: p.get("number").and_then(Value::as_i64).unwrap_or(0), state: s(p, "state"), title: s(p, "title") });
    Space { session: s(x, "session"), window: s(x, "window"), name: s(x, "name"), root: s(x, "root"), branch: s(x, "branch"),
        dirty: b(x, "dirty"), state: s(x, "state"), here: b(x, "here"), pr }
}

impl Nav {
    /// Takes a fresh `rexs list --json`. Says whether anything changed.
    fn update(&mut self, json: &str) -> bool {
        let Ok(v) = serde_json::from_str::<Value>(json) else {
            let e = "rexs list didn't answer".to_string();
            let changed = self.err != e;
            self.err = e;
            return changed;
        };
        let arr = |k: &str| v.get(k).and_then(Value::as_array).cloned().unwrap_or_default();
        let spaces: Vec<Space> = arr("spaces").iter().map(space_of).collect();
        let worktrees: Vec<Worktree> = arr("worktrees").iter().map(|x| Worktree { project: s(x, "project"), path: s(x, "path"), branch: s(x, "branch") }).collect();
        let remotes: Vec<Remote> = arr("remotes").iter().map(|x| Remote {
            label: s(x, "label"), icon: s(x, "icon"),
            spaces: x.get("spaces").and_then(Value::as_array).map(|a| a.iter().map(space_of).collect()).unwrap_or_default(),
        }).collect();
        let down: Vec<String> = arr("down").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let agents: Vec<Agent> = arr("agents").iter().map(|x| Agent {
            block: s(x, "block"), session: s(x, "session"), window: s(x, "window"), group: s(x, "group"),
            name: s(x, "name"), icon_png: s(x, "icon_png"), tile: s(x, "icon_tile"), app: s(x, "app"), state: s(x, "state"), msg: s(x, "msg"), age: s(x, "age"), host: s(x, "host"),
        }).collect();
        for a in &agents {
            if !a.icon_png.is_empty() && !self.icons.contains_key(&a.icon_png) && let Some(px) = load_png(&a.icon_png) {
                self.icons.insert(a.icon_png.clone(), px);
            }
        }
        let host = s(&v, "host");
        let changed = !self.loaded || spaces != self.spaces || agents != self.agents || worktrees != self.worktrees
            || remotes != self.remotes || down != self.down || host != self.host || !self.err.is_empty();
        (self.host, self.spaces, self.worktrees, self.remotes, self.down, self.agents) = (host, spaces, worktrees, remotes, down, agents);
        self.loaded = true;
        self.err.clear();
        // An agent that's gone takes its peek with it.
        if let Some(p) = self.peek.clone() && self.agent(&p).is_none() { self.close_peek(); }
        changed
    }

    /// Everything the keyboard can land on, top to bottom.
    fn items(&self) -> Vec<Item> {
        let mut v: Vec<Item> = self.spaces.iter().map(|s| Item::Space(String::new(), s.clone())).collect();
        v.extend(self.worktrees.iter().cloned().map(Item::Worktree));
        for r in &self.remotes { v.extend(r.spaces.iter().map(|s| Item::Space(r.label.clone(), s.clone()))); }
        v.extend(self.agents.iter().cloned().map(Item::Agent));
        v
    }

    /// The pull request of the session the keyboard is on, if it has one.
    fn selected_pr(&self) -> Option<&Pr> {
        let k = self.sel.as_deref()?;
        let mut all = self.spaces.iter().map(|s| (String::new(), s)).chain(self.remotes.iter().flat_map(|r| r.spaces.iter().map(move |s| (r.label.clone(), s))));
        all.find(|(h, s)| format!("s:{h}:{}", s.session) == k).and_then(|(_, s)| s.pr.as_ref())
    }

    fn agent(&self, key: &str) -> Option<Agent> { self.agents.iter().find(|a| i_key(a) == key).cloned() }

    fn here(&self) -> Option<&Space> { self.spaces.iter().find(|s| s.here) }

    fn say(&mut self, note: impl Into<String>) { self.note = note.into(); self.note_at = Some(Instant::now()); }

    fn move_sel(&mut self, d: i32) {
        let items = self.items();
        if items.is_empty() { return; }
        let at = self.sel.as_ref().and_then(|k| items.iter().position(|i| &i.key() == k));
        let next = match at {
            None => if d > 0 { 0 } else { items.len() - 1 },
            Some(i) => (i as i32 + d).clamp(0, items.len() as i32 - 1) as usize,
        };
        self.sel = Some(items[next].key());
    }

    /// Tab: to the first agent, or back to the first space.
    fn hop(&mut self) {
        let items = self.items();
        let in_agents = self.sel.as_ref().is_some_and(|k| k.starts_with("a:"));
        let target = if in_agents { items.iter().find(|i| !matches!(i, Item::Agent(_))) } else { items.iter().find(|i| matches!(i, Item::Agent(_))) };
        if let Some(t) = target.or(items.first()) { self.sel = Some(t.key()); }
    }

    fn activate(&mut self) {
        let Some(k) = self.sel.clone() else { return };
        match self.items().into_iter().find(|i| i.key() == k) {
            Some(Item::Space(h, sp)) => go(&h, &sp.session, &sp.window, ""),
            Some(Item::Worktree(w)) => self.run("Starting", vec!["session".into(), format!("{}/{}", w.project, w.branch), w.path.clone()], true),
            Some(Item::Agent(a)) => go(&a.host, &a.session, &a.window, &a.block),
            None => {}
        }
    }

    fn toggle_peek(&mut self, key: String) {
        if self.peek.as_deref() == Some(key.as_str()) { self.close_peek(); return; }
        let Some(a) = self.agent(&key) else { return };
        self.peek = Some(key.clone());
        self.sel = Some(key);
        self.peek_text.clear();
        self.reply.clear();
        self.reply.focused = false;
        *PEEK.lock().unwrap() = Some((a.block.clone(), a.host.clone()));
    }

    fn close_peek(&mut self) {
        self.peek = None;
        self.peek_text.clear();
        self.reply.focused = false;
        *PEEK.lock().unwrap() = None;
    }

    fn open_new(&mut self) {
        self.new_open = true;
        self.new_name.clear();
        self.new_name.focused = true;
        self.reply.focused = false;
    }

    fn close_new(&mut self) {
        self.new_open = false;
        self.new_name.focused = false;
    }

    fn submit_new(&mut self) {
        let name = self.new_name.text.trim().to_string();
        if name.is_empty() { return; }
        let args = match self.here().filter(|h| !h.root.is_empty()) {
            Some(h) => vec!["worktree".into(), h.root.clone(), name],
            None => vec!["session".into(), name],
        };
        self.new_name.focused = false;
        self.run("Creating", args, true);
    }

    fn submit_reply(&mut self) {
        let words = self.reply.text.trim().to_string();
        let Some(a) = self.peek.clone().and_then(|k| self.agent(&k)) else { return };
        if words.is_empty() || a.state == "blocked" { return; }
        let mut args = vec!["say".to_string(), a.block.clone(), words];
        if !a.host.is_empty() { args.extend(["--host".into(), a.host.clone()]); }
        self.reply.clear();
        self.run("Sending", args, false);
    }

    /// Runs `rexs ARGS` on a thread; `leave` closes the view when it works (it switched).
    fn run(&mut self, doing: &'static str, mut args: Vec<String>, leave: bool) {
        if let Ok(client) = std::env::var("REXS_CLIENT") { args.extend(["--client".into(), client]); }
        self.busy = true;
        self.say(format!("{doing}…"));
        std::thread::spawn(move || {
            let res = match Command::new(rexs()).args(&args).output() {
                Ok(o) if o.status.success() => Ok(()),
                Ok(o) => Err(String::from_utf8_lossy(&o.stderr).trim().trim_start_matches("rexs: ").to_string()),
                Err(e) => Err(e.to_string()),
            };
            if res.is_ok() && leave { crate::QUIT.store(true, Ordering::Relaxed); }
            send(Msg::Done(doing, res));
        });
    }

    fn typing(&self) -> bool { self.reply.focused || self.new_name.focused }

    fn key(&mut self, k: &KeyEvent) {
        match &k.key {
            Key::Up => self.move_sel(-1),
            Key::Down => self.move_sel(1),
            Key::Tab => self.hop(),
            Key::Enter => self.activate(),
            Key::Right => if let Some(k) = self.sel.clone().filter(|k| k.starts_with("a:")) && self.peek.as_ref() != Some(&k) { self.toggle_peek(k) },
            Key::Left => if self.peek.is_some() { self.close_peek() },
            Key::Text(t) => for ch in t.chars() {
                match ch {
                    'j' => self.move_sel(1),
                    'k' => self.move_sel(-1),
                    'q' => crate::QUIT.store(true, Ordering::Relaxed),
                    'n' | '+' => self.open_new(),
                    '1'..='9' => if let Some(a) = self.agents.get(ch as usize - '1' as usize) { go(&a.host, &a.session, &a.window, &a.block) },
                    ' ' => if let Some(k) = self.sel.clone().filter(|k| k.starts_with("a:")) { self.toggle_peek(k) },
                    'r' => if self.peek.clone().and_then(|k| self.agent(&k)).is_some_and(|a| a.state != "blocked") { self.reply.focused = true; self.reply.clear(); },
                    _ => {}
                }
                if self.typing() { break; } // the rest of the text isn't for us
            },
            _ => {}
        }
    }

    /// Escape: out of a field, then out of a peek, then away.
    fn escape(&mut self) {
        if self.new_open { self.close_new(); }
        else if self.reply.focused { self.reply.focused = false; }
        else if self.peek.is_some() { self.close_peek(); }
        else { crate::QUIT.store(true, Ordering::Relaxed); }
    }
}

/// Between frames: new data, finished commands, keys, the spinner. Says whether to draw.
pub fn tick(n: &mut Nav, rx: &mpsc::Receiver<Msg>) -> bool {
    let mut changed = false;
    while let Ok(m) = rx.try_recv() {
        match m {
            Msg::List(json) => changed |= n.update(&json),
            Msg::Peek(block, txt) => {
                if n.peek.as_ref().and_then(|k| n.agent(k)).is_some_and(|a| a.block == block) && txt != n.peek_text {
                    n.peek_text = txt;
                    changed = true;
                }
            }
            Msg::Done(doing, res) => {
                n.busy = false;
                match res {
                    Ok(()) => n.say(if doing == "Sending" { "Sent" } else { "Done" }),
                    Err(e) => n.say(if e.is_empty() { format!("{doing} failed") } else { e }),
                }
                changed = true;
            }
        }
    }
    let keys: Vec<KeyEvent> = std::mem::take(&mut *NAV_KEYS.lock().unwrap());
    let named: Vec<String> = std::mem::take(&mut *crate::NAMED.lock().unwrap());
    for name in &named {
        match name.as_str() {
            "escape" => n.escape(),
            "shift+tab" => n.hop(),
            "ctrl+c" => crate::QUIT.store(true, Ordering::Relaxed),
            "focus-in" => n.away = false,
            "focus-out" => n.away = true,
            _ => {}
        }
    }
    for k in &keys { n.key(k); }
    changed |= !keys.is_empty() || !named.is_empty();
    NAV_ON.store(!n.typing(), Ordering::Relaxed);
    if n.note_at.is_some_and(|t| t.elapsed() > Duration::from_secs(4)) && !n.busy { n.note_at = None; n.note.clear(); changed = true; }
    // The spinner turns once every 1.4 s, in quarter-second steps (each step is a whole new
    // picture through the terminal), while anything shown is working and the pane is in use.
    let working = !n.away && n.agents.iter().any(|a| a.state == "working")
        || n.spaces.iter().chain(n.remotes.iter().flat_map(|r| &r.spaces)).any(|s| s.state == "working");
    if working {
        let now = Instant::now();
        let dt = n.spun.map_or(0.0, |t| now.duration_since(t).as_secs_f32());
        if n.spun.is_none() || dt >= 0.25 {
            n.spin = (n.spin + dt * std::f32::consts::TAU / 1.4) % std::f32::consts::TAU;
            n.spun = Some(now);
            changed = true;
        }
    } else { n.spun = None; }
    changed
}

fn load_png(path: &str) -> Option<Pixels> {
    let f = std::fs::File::open(path).ok()?;
    let mut dec = png::Decoder::new(std::io::BufReader::new(f));
    dec.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    let mut r = dec.read_info().ok()?;
    let mut buf = vec![0; r.output_buffer_size()?];
    let info = r.next_frame(&mut buf).ok()?;
    if info.color_type != png::ColorType::Rgba { return None; }
    buf.truncate(info.buffer_size());
    Some(Pixels::from_rgba(info.width, info.height, buf))
}

/// Where rexs is: $REXS_BIN, ~/.local/bin/rexs, or on PATH.
pub fn rexs() -> String {
    if let Ok(b) = std::env::var("REXS_BIN") { return b; }
    let home = std::env::var("HOME").unwrap_or_default();
    let p = format!("{home}/.local/bin/rexs");
    if std::path::Path::new(&p).exists() { p } else { "rexs".into() }
}

/// Starts the threads: `rexs list --json` every two seconds, and the peeked agent's lines
/// every second.
pub fn feed() -> mpsc::Receiver<Msg> {
    ACTIVE.store(true, Ordering::Relaxed);
    let (tx, rx) = mpsc::channel();
    let _ = TX.set(Mutex::new(tx.clone()));
    let list = tx.clone();
    std::thread::spawn(move || {
    // The last scan rexs kept, painted at once; the fresh one follows in a moment.
    if let Some(dir) = std::env::var_os("HOME") {
        let f = std::path::Path::new(&dir).join("Library/Caches/rexs/last.json");
        let fresh = std::fs::metadata(&f).and_then(|m| m.modified()).ok()
            .and_then(|t| t.elapsed().ok()).is_some_and(|age| age < Duration::from_secs(600));
        if fresh && let Ok(json) = std::fs::read_to_string(&f) { let _ = list.send(Msg::List(json)); }
    }
    loop {
        if let Ok(out) = Command::new(rexs()).args(["list", "--json"]).output()
            && list.send(Msg::List(String::from_utf8_lossy(&out.stdout).into_owned())).is_err() { return; }
        std::thread::sleep(Duration::from_secs(2));
    }
    });
    std::thread::spawn(move || loop {
        let want = PEEK.lock().unwrap().clone();
        if let Some((block, host)) = want {
            let mut cmd = Command::new(rexs());
            cmd.args(["peek", &block]);
            if !host.is_empty() { cmd.args(["--host", &host]); }
            if let Ok(out) = cmd.output()
                && tx.send(Msg::Peek(block, String::from_utf8_lossy(&out.stdout).into_owned())).is_err() { return; }
            std::thread::sleep(Duration::from_millis(1000));
        } else {
            std::thread::sleep(Duration::from_millis(150));
        }
    });
    rx
}

/// Switches the app that opened us to a session (and tab, and pane), then closes.
fn go(host: &str, session: &str, window: &str, block: &str) {
    let mut cmd = Command::new(rexs());
    cmd.arg("go").arg(session);
    if !window.is_empty() { cmd.arg(window); }
    if !block.is_empty() { cmd.arg(block); }
    if !host.is_empty() { cmd.args(["--host", host]); }
    if let Ok(client) = std::env::var("REXS_CLIENT") { cmd.args(["--client", &client]); }
    let _ = cmd.output();
    crate::QUIT.store(true, Ordering::Relaxed);
}

fn t(s: impl rune::IntoTextStr, size: f32, weight: f32, color: &str) -> El {
    text(s).font(TextStyle::new(size, weight)).color(c(color))
}

fn badge(name: &str) -> El {
    let h = name.bytes().fold(0u32, |h, b| h.wrapping_mul(31).wrapping_add(b as u32));
    let letter: String = name.chars().find(|c| c.is_alphanumeric()).map(|c| c.to_uppercase().collect()).unwrap_or_else(|| "?".into());
    row().size(24.0, 24.0).radius(7.0).fill(c(BADGES[h as usize % BADGES.len()])).center()
        .child(t(letter, 13.0, 700.0, "#ffffff"))
}

/// The mark for an agent state, as Herdr draws them. Working turns: a ring fading round.
fn mark(state: &str, spin: f32) -> El {
    match state {
        "blocked" => row().h(24.0).px(9.0).radius(7.0).fill(c(AMBER_BG)).center().child(t("Needs you", 12.5, 600.0, AMBER)),
        "error" => row().h(24.0).px(9.0).radius(7.0).fill(c("#3a1c1c")).center().child(t("Error", 12.5, 600.0, RED)),
        "working" => el().size(13.0, 13.0).radius(6.5).border_gradient(2.0, c(BLUE), c("#7fa6f81a")).rotate(spin).rotate_motion(rune::Anim::INSTANT),
        "done" => el().size(8.0, 8.0).radius(4.0).fill(c(GREEN)),
        "idle" => el().size(9.0, 9.0).radius(4.5).border(1.5, c(FAINT)),
        _ => el(),
    }
}

fn section(label: &str) -> El {
    row().w_full().px(16.0).pt(18.0).pb(8.0).items_center().child(t(label, 14.0, 500.0, DIM))
}

/// A row that the keyboard can land on: lit when selected, tinted when it's where you are.
fn pickable(r: El, selected: bool, here: bool) -> El {
    let r = r.w_full().px(10.0).gap(11.0).radius(10.0).items_center().hover(c(HOVER));
    if selected { r.fill(c(SEL)).border(1.0, c(SEL_EDGE)) } else if here { r.fill(c(HERE)) } else { r }
}

fn space_row(host: &str, sp: &Space, sel: bool, spin: f32) -> El {
    let (h, session, window) = (host.to_string(), sp.session.clone(), sp.window.clone());
    let key = format!("s:{host}:{}", sp.session);
    let mut r = pickable(row().key(key).role("button").label(sp.name.as_str()).focusable(true).h(40.0), sel, sp.here)
        .on_press(move |_: &mut Nav| go(&h, &session, &window, ""))
        .child(badge(&sp.name))
        // The name keeps a few letters whatever else the row carries; the branch gives way first.
        .child(t(sp.name.as_str(), 15.0, 500.0, TEXT).truncate().shrink().min_w(64.0))
        .child(el().grow(1.0));
    // A pull request stands for its branch (the footer names both when the row is picked).
    match &sp.pr {
        Some(pr) => r = r.child(pr_pill(pr)),
        None if !sp.branch.is_empty() => r = r.child(t(sp.branch.as_str(), 13.5, 400.0, DIM).truncate().shrink_by(4.0).min_w(0.0)),
        None => {}
    }
    if sp.dirty { r = r.child(el().size(7.0, 7.0).radius(3.5).fill(c(TAN))); }
    r.child(row().w(18.0).justify_end().child(small_mark(&sp.state, spin)))
}

/// A session row's mark: the agent marks, with Needs you and Error as small chips (the
/// Agents list below says them in words).
fn small_mark(state: &str, spin: f32) -> El {
    match state {
        "blocked" => row().size(18.0, 18.0).radius(5.0).fill(c(AMBER_BG)).center().child(t("!", 12.5, 800.0, AMBER)),
        "error" => row().size(18.0, 18.0).radius(5.0).fill(c(RED_BG)).center().child(t("!", 12.5, 800.0, RED)),
        _ => mark(state, spin),
    }
}

/// How a pull request's verdict looks: its icon, ink and chip, and a few words for the footer.
fn pr_look(state: &str) -> (&'static Icon, &'static str, &'static str, &'static str) {
    match state {
        "conflict" => (&CROSS_ICON, RED, RED_BG, "has a conflict"),
        "failing" => (&CROSS_ICON, RED, RED_BG, "CI failing"),
        "changes" => (&PR_ICON, RED, RED_BG, "changes requested"),
        "ready" => (&CHECK_ICON, GREEN, GREEN_BG, "approved, ready to merge"),
        "approved" => (&PR_ICON, GREEN, GREEN_BG, "approved"),
        "running" => (&PR_ICON, BLUE, BLUE_BG, "CI running"),
        "review" => (&PR_ICON, AMBER, AMBER_BG, "waiting for review"),
        "merged" => (&MERGED_ICON, PURPLE, PURPLE_BG, "merged"),
        "closed" => (&PR_ICON, FAINT, "#ffffff08", "closed"),
        _ => (&PR_ICON, DIM, "#ffffff0d", "draft"),
    }
}

/// The pull request chip on a session row: its verdict's icon and colour, and its number.
fn pr_pill(pr: &Pr) -> El {
    let (ic, ink, bg, _) = pr_look(&pr.state);
    row().h(20.0).px(5.0).gap(3.0).radius(6.0).fill(c(bg)).items_center()
        .child(icon(ic, 12.0).color(c(ink)))
        .child(t(format!("{}", pr.number), 12.0, 600.0, ink))
}

/// What the agents are up to, at a glance: a bar split by state, and the counts that matter.
fn summary(agents: &[Agent]) -> El {
    let count = |st: &str| agents.iter().filter(|a| a.state == st).count();
    let (working, blocked, done, error) = (count("working"), count("blocked"), count("done"), count("error"));
    let idle = agents.len() - working - blocked - done - error;
    let mut bar = row().w_full().h(4.0).gap(2.0);
    for (n, color) in [(blocked, AMBER), (error, RED), (working, BLUE), (done, GREEN), (idle, "#ffffff1f")] {
        if n > 0 { bar = bar.child(el().grow(n as f32).h_full().radius(2.0).fill(c(color))); }
    }
    let mut words = row().w_full().gap(10.0).items_center();
    let mut word = |n: usize, what: &str, color: &str, dot: El| {
        if n > 0 {
            words = std::mem::replace(&mut words, row()).child(row().gap(5.0).items_center().child(dot).child(t(format!("{n} {what}").trim_end().to_string(), 12.5, 500.0, color)));
        }
    };
    // Words when there's room (one or two kinds); when crowded, words only for what needs
    // you, and the rest is a mark and a count, as on the rows.
    let roomy = [blocked, error, working, done, idle].iter().filter(|&&n| n > 0).count() <= 2;
    let say = |w: &'static str| if roomy { w } else { "" };
    word(blocked, "need you", AMBER, el().size(7.0, 7.0).radius(3.5).fill(c(AMBER)));
    word(error, say("error"), RED, el().size(7.0, 7.0).radius(3.5).fill(c(RED)));
    word(working, say("working"), DIM, el().size(9.0, 9.0).radius(4.5).border(1.5, c(BLUE)));
    word(done, say("done"), DIM, el().size(7.0, 7.0).radius(3.5).fill(c(GREEN)));
    word(idle, say("idle"), FAINT, el().size(8.0, 8.0).radius(4.0).border(1.5, c(FAINT)));
    col().w_full().px(16.0).pb(6.0).gap(7.0).child(bar).child(words.truncate())
}

fn host_header(icon: &str, label: &str) -> El {
    let glyph = match icon { "server.rack" => "▤", "cloud" => "☁", _ => "▭" };
    row().w_full().px(10.0).h(30.0).items_center().gap(8.0)
        .child(t(glyph, 13.0, 500.0, DIM))
        .child(t(label, 13.5, 500.0, DIM).truncate().shrink().min_w(0.0))
        .child(el().grow(1.0))
        .child(el().size(7.0, 7.0).radius(3.5).fill(c(GREEN)))
}

/// Whether a "#rrggbb" colour is light enough to want dark ink on it.
fn light(hex: &str) -> bool {
    let h = hex.trim_start_matches('#');
    let ch = |i: usize| u8::from_str_radix(h.get(i..i + 2).unwrap_or("00"), 16).unwrap_or(0) as f32;
    0.299 * ch(0) + 0.587 * ch(2) + 0.114 * ch(4) > 160.0
}

/// An agent's icon as Rex's sidebar draws it: Rex's own glyph on a tile in the agent's colour,
/// or the first letter of its program on one when Rex has no glyph for it.
fn icon_of(a: &Agent, icons: &HashMap<String, Pixels>) -> El {
    let tile = if a.tile.is_empty() { "#4a4d57" } else { a.tile.as_str() };
    let r = row().size(22.0, 22.0).radius(6.0).fill(c(tile)).center();
    match icons.get(&a.icon_png) {
        Some(px) => r.child(el().size(15.0, 15.0).pixels(px)),
        None => r.child(t(a.app.chars().find(|c| c.is_alphanumeric()).map(|c| c.to_uppercase().to_string()).unwrap_or_default(),
            12.0, 700.0, if light(tile) { "#16161a" } else { "#ffffff" })),
    }
}

fn agent_row(n: &Nav, a: &Agent, num: usize) -> El {
    let key = i_key(a);
    let open = n.peek.as_deref() == Some(key.as_str());
    let selected = n.sel.as_deref() == Some(key.as_str());
    let ink = if a.state == "idle" { DIM } else { TEXT };
    let k = key.clone();
    // What it's doing right now, under its name: Rex's latest word from the agent.
    let mut words = col().shrink().min_w(0.0).gap(1.0).child(t(a.name.as_str(), 15.0, 500.0, ink).truncate().min_w(0.0));
    if !a.msg.is_empty() && !open {
        words = words.child(t(a.msg.as_str(), 12.0, 400.0, if a.state == "blocked" { AMBER } else { FAINT }).truncate().min_w(0.0));
    }
    let digit = if num <= 9 { format!("{num}") } else { String::new() };
    let head = pickable(row().key(key).role("button").label(a.name.as_str()).focusable(true).h(if a.msg.is_empty() || open { 38.0 } else { 48.0 }), selected && !open, false)
        .on_press(move |n: &mut Nav| n.toggle_peek(k.clone()))
        .child(row().w(8.0).ml(-3.0).mr(-5.0).child(t(digit, 10.5, 500.0, FAINT)))
        .child(icon_of(a, &n.icons))
        .child(words)
        .child(el().grow(1.0))
        // Waiting on you: the chip says so, and how long matters less than the room for its name.
        .child(t(if a.state == "blocked" { "" } else { a.age.as_str() }, 13.0, 400.0, FAINT))
        .child(row().w(if a.state == "blocked" { 84.0 } else { 18.0 }).justify_end().child(mark(&a.state, n.spin)));
    if !open { return head; }
    col().w_full().radius(12.0).fill(c(CARD)).border(1.0, c(if selected { SEL_EDGE } else { LINE })).pb(10.0)
        .child(head)
        .child(peek_card(n, a))
}

/// An open agent: its last lines, a field to send it a message, and Go to pane.
fn peek_card(n: &Nav, a: &Agent) -> El {
    let mut lines = col().w_full().px(12.0).gap(1.0);
    if n.peek_text.is_empty() {
        lines = lines.child(t("…", 12.0, 400.0, FAINT));
    }
    for l in n.peek_text.lines() {
        lines = lines.child(t(if l.trim().is_empty() { " " } else { l }, 11.5, 400.0, DIM).truncate().w_full().min_w(0.0));
    }
    let (host, session, window, block) = (a.host.clone(), a.session.clone(), a.window.clone(), a.block.clone());
    let field = text_input(&n.reply, TextStyle::new(13.5, 400.0)).key("reply").w_full()
        .color(c(TEXT))
        .placeholder(format!("Message {}…", a.name), c(FAINT))
        .on_edit(|n: &mut Nav| &mut n.reply)
        .on_submit(|n: &mut Nav, _| n.submit_reply());
    // An agent waiting on a question gets no reply from here: a message ends in Enter, and
    // Enter can pick the question's default answer. It's answered in its pane.
    let well = if a.state == "blocked" {
        row().w_full().px(10.0).py(8.0).radius(9.0).fill(c(AMBER_BG))
            .child(t("Waiting on you: answer in its pane", 12.5, 500.0, AMBER).truncate().shrink().min_w(0.0))
    } else {
        row().w_full().px(10.0).py(8.0).radius(9.0).fill(c("#00000040"))
            .border(1.0, c(if n.reply.focused { SEL_EDGE } else { LINE })).child(field)
    };
    let go_btn = row().key("go-pane").role("button").label("Go to pane").focusable(true)
        .h(30.0).px(12.0).radius(8.0).fill(c("#ffffff10")).hover(c(HOVER)).center()
        .on_press(move |_: &mut Nav| go(&host, &session, &window, &block))
        .child(t("Go to pane ›", 13.0, 600.0, TEXT));
    col().w_full().gap(10.0).pt(4.0)
        .child(lines)
        .child(col().w_full().px(10.0).gap(8.0).child(well).child(row().w_full().child(el().grow(1.0)).child(go_btn)))
}

fn new_field(n: &Nav) -> El {
    let what = match n.here().filter(|h| !h.root.is_empty()) {
        Some(h) => format!("New branch in {}", h.name),
        None => "New session name".to_string(),
    };
    let field = text_input(&n.new_name, TextStyle::new(14.0, 400.0)).key("new-name").w_full()
        .color(c(TEXT))
        .placeholder(what, c(FAINT))
        .on_edit(|n: &mut Nav| &mut n.new_name)
        .on_submit(|n: &mut Nav, _| n.submit_new());
    row().w_full().px(6.0).pb(6.0)
        .child(row().w_full().px(10.0).py(8.0).radius(9.0).fill(c("#00000040")).border(1.0, c(SEL_EDGE)).child(field))
}

pub fn view(n: &Nav, cx: &mut Cx<Nav>) -> El {
    // Every frame in motion is a whole picture through the terminal: changes land at once.
    cx.reduced_motion(true);
    let sel = n.sel.as_deref().unwrap_or("");
    let plus = row().key("new").role("button").label("New worktree or session").focusable(true)
        .size(26.0, 26.0).radius(7.0).hover(c(HOVER)).center()
        .on_press(|n: &mut Nav| if n.new_open { n.close_new() } else { n.open_new() })
        .child(t(if n.new_open { "×" } else { "+" }, 17.0, 400.0, DIM));
    let header = row().w_full().pl(16.0).pr(12.0).pt(16.0).pb(6.0).items_center()
        .child(t("Rex Sessions", 14.0, 500.0, DIM)).child(el().grow(1.0)).child(plus);

    let mut spaces = col().w_full().px(6.0).gap(2.0);
    if n.new_open { spaces = spaces.child(new_field(n)); }
    spaces = spaces.child(host_header("macbook", if n.host.is_empty() { "This Mac" } else { n.host.as_str() }));
    for sp in &n.spaces { spaces = spaces.child(space_row("", sp, sel == format!("s::{}", sp.session), n.spin)); }
    for w in &n.worktrees {
        let (label, path) = (format!("{}/{}", w.project, w.branch), w.path.clone());
        let picked = sel == format!("w:{}", w.path);
        spaces = spaces.child(pickable(row().key(format!("w:{}", w.path)).role("button").label(label.as_str()).h(34.0), picked, false)
            .on_press(move |n: &mut Nav| n.run("Starting", vec!["session".into(), label.clone(), path.clone()], true))
            .child(row().size(24.0, 24.0).radius(7.0).border(1.0, c(LINE)).center().child(t("+", 13.0, 500.0, FAINT)))
            .child(t(w.project.as_str(), 14.0, 400.0, FAINT).truncate().shrink().min_w(0.0))
            .child(el().grow(1.0))
            .child(t(w.branch.as_str(), 13.0, 400.0, FAINT).truncate().shrink().min_w(0.0)));
    }
    for r in &n.remotes {
        spaces = spaces.child(el().h(8.0)).child(host_header(&r.icon, &r.label));
        if r.spaces.is_empty() { spaces = spaces.child(row().px(10.0).h(28.0).items_center().child(t("No sessions", 13.0, 400.0, FAINT))); }
        for sp in &r.spaces { spaces = spaces.child(space_row(&r.label, sp, sel == format!("s:{}:{}", r.label, sp.session), n.spin)); }
    }
    if !n.down.is_empty() {
        let names = n.down.join(", ");
        spaces = spaces.child(row().w_full().px(10.0).pt(10.0).h(34.0).items_center().gap(6.0)
            .child(t(format!("{} disconnected", n.down.len()), 13.0, 500.0, FAINT))
            .child(t(format!("· {names}"), 12.5, 400.0, FAINT).truncate().shrink().min_w(0.0)));
    }

    let mut agents = col().w_full().px(6.0).gap(2.0);
    if n.agents.is_empty() {
        agents = agents.child(row().px(10.0).h(34.0).items_center().child(t("No agents running", 14.0, 400.0, FAINT)));
    }
    let mut last = "";
    for (i, a) in n.agents.iter().enumerate() {
        if a.group != last {
            agents = agents.child(row().w_full().px(10.0).pt(if last.is_empty() { 0.0 } else { 10.0 }).h(28.0).items_center()
                .child(t(a.group.as_str(), 13.0, 500.0, FAINT).truncate().shrink().min_w(0.0)));
            last = &a.group;
        }
        agents = agents.child(agent_row(n, a, i + 1));
    }

    let footer = if !n.err.is_empty() { t(n.err.as_str(), 12.5, 400.0, RED) }
        else if !n.note.is_empty() { t(n.note.as_str(), 12.5, 500.0, if n.busy { DIM } else { TEXT }) }
        else if !n.loaded { t("Reading sessions…", 12.5, 400.0, FAINT) }
        else if n.peek.is_some() { t("r reply · ← back · ↵ go", 12.5, 400.0, FAINT) }
        else if let Some(pr) = n.selected_pr() {
            let (_, ink, _, words) = pr_look(&pr.state);
            row().w_full().gap(6.0).child(t(format!("#{} {words}", pr.number), 12.5, 600.0, ink))
                .child(t(pr.title.as_str(), 12.5, 400.0, DIM).truncate().shrink().min_w(0.0))
        }
        else { t("tap or ↵ go · 1–9 agent · n new", 12.5, 400.0, FAINT) };

    // No fill of its own: the pane's background shows, so the picture meets Rex's padding
    // around it without a seam.
    col().w_full().h_full()
        .child(header)
        .child(if n.agents.is_empty() { el() } else { summary(&n.agents) })
        .child(col().w_full().child(spaces).scroll(ScrollSpec { stick_bottom: false }).shrink().min_h(0.0).max_h_frac(0.5))
        .child(el().h(1.0).w_full().mt(14.0).fill(c(LINE)))
        .child(section("Agents"))
        .child(col().w_full().grow(1.0).child(agents).scroll(ScrollSpec { stick_bottom: false }).min_h(0.0))
        .child(row().w_full().px(16.0).py(10.0).child(footer.truncate()))
}
