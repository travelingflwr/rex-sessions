//! rexs-ui: Rex Sessions drawn by Rune, in the Rex pane `rexs open` makes. Every session on
//! this machine and your other hosts, then the agents. Data and actions come from `rexs`.

mod keys;
mod sessions;
mod term;

use std::sync::Mutex;
use std::sync::atomic::AtomicBool;

/// Set to leave: the view's q, Escape at the top, or a switch that worked.
pub static QUIT: AtomicBool = AtomicBool::new(false);
/// Keys that arrive by name (Escape, Shift+Tab, Ctrl+C, focus reports), for the view.
pub static NAMED: Mutex<Vec<String>> = Mutex::new(Vec::new());

fn main() {
    if let Some(a) = std::env::args().nth(1) {
        match a.as_str() {
            "--version" | "-V" => { println!("rexs-ui {}", env!("CARGO_PKG_VERSION")); return; }
            _ => { eprintln!("rexs-ui takes no arguments: run it with rexs open"); std::process::exit(2); }
        }
    }
    // Focus reports, so the spinner rests while the pane isn't the one in use.
    print!("\x1b[?1004h");
    let rx = sessions::feed();
    term::host(sessions::Nav::default(), sessions::view, sessions::describe, move |rt| {
        let changed = sessions::tick(&mut rt.state, &rx);
        if changed { rt.invalidate(); }
        changed
    }, || {});
}
