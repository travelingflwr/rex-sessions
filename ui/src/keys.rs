//! Keys from the terminal, as Rune key events, for surfaces you type in.
//!
//! The host asks for the kitty keyboard protocol's first level (`CSI > 1 u`, "disambiguate"),
//! so Escape, Shift+Enter and Ctrl+letters arrive as `CSI code ; mods u`, and for bracketed
//! paste, so a paste arrives whole. Legacy sequences (arrows, Home, Delete) and plain bytes
//! are read too, for terminals that don't do either.
//!
//! Shortcuts that aren't typing (Escape, Ctrl+O, Ctrl+Y) come back by name, for the
//! surface's buttons; Ctrl+D leaves. Ctrl+A, E, U and W edit as they do in a shell.

use rune::{Key, Mods};

pub enum In {
    Key(Key, Mods),
    Named(String),
    Paste(String),
    Quit,
    Skip,
}

pub enum Parsed {
    /// Not a whole sequence yet: wait for more bytes.
    Wait,
    /// The first `n` bytes made this.
    Got(usize, In),
}

const ESC: u8 = 0x1b;

fn mods_of(m: u32) -> Mods {
    let b = m.saturating_sub(1);
    Mods { shift: b & 1 != 0, alt: b & 2 != 0, ctrl: b & 4 != 0, cmd: b & 8 != 0, logo: b & 8 != 0 }
}

/// Ctrl plus a letter: a shortcut, a shell-style edit, or leaving.
fn ctrl_letter(l: char, mods: Mods) -> In {
    let none = Mods { ctrl: false, ..mods };
    match l {
        'd' => In::Quit,
        'a' => In::Key(Key::Home, none),
        'e' => In::Key(Key::End, none),
        'u' => In::Key(Key::Backspace, Mods { cmd: true, ..none }),
        'w' => In::Key(Key::Backspace, Mods { alt: true, ..none }),
        'c' => In::Named("ctrl+c".into()),
        _ => In::Named(format!("ctrl+{l}")),
    }
}

/// A key the kitty protocol names by its code (and modifiers).
fn kitty(code: u32, mods: Mods) -> In {
    match code {
        27 => In::Named("escape".into()),
        13 => In::Key(Key::Enter, mods),
        9 if mods.shift => In::Named("shift+tab".into()),
        9 => In::Key(Key::Tab, mods),
        127 | 8 => In::Key(Key::Backspace, mods),
        c if mods.ctrl && (b'a' as u32..=b'z' as u32).contains(&c) => ctrl_letter(c as u8 as char, mods),
        c if mods.cmd => match char::from_u32(c) {
            Some(ch) => In::Key(Key::Command(ch.to_ascii_lowercase()), mods),
            None => In::Skip,
        },
        c => match char::from_u32(c) {
            Some(ch) if !ch.is_control() => {
                let ch = if mods.shift { ch.to_uppercase().next().unwrap_or(ch) } else { ch };
                In::Key(Key::Text(ch.to_string()), Mods { shift: false, ..mods })
            }
            _ => In::Skip,
        },
    }
}

pub fn parse(b: &[u8]) -> Parsed {
    if b.is_empty() { return Parsed::Wait; }
    if b[0] == ESC {
        if b.len() == 1 { return Parsed::Got(1, In::Named("escape".into())); }
        if b.starts_with(b"\x1b[200~") {
            let Some(end) = find(b, b"\x1b[201~") else { return Parsed::Wait };
            let s = String::from_utf8_lossy(&b[6..end]).replace("\r\n", "\n").replace('\r', "\n");
            return Parsed::Got(end + 6, In::Paste(s));
        }
        if b[1] == b'[' || b[1] == b'O' {
            // CSI: parameters, then one final byte.
            let Some(fin) = b[2..].iter().position(|&c| (0x40..=0x7e).contains(&c)) else {
                return if b.len() > 64 { Parsed::Got(b.len(), In::Skip) } else { Parsed::Wait };
            };
            let end = 2 + fin;
            let params = String::from_utf8_lossy(&b[2..end]).to_string();
            let nums: Vec<u32> = params.split([';', ':']).map(|p| p.parse().unwrap_or(0)).collect();
            let m = mods_of(*nums.get(1).unwrap_or(&1));
            let k = |key: Key| In::Key(key, m);
            let got = match b[end] {
                b'u' => kitty(nums.first().copied().unwrap_or(0), m),
                b'A' => k(Key::Up),
                b'B' => k(Key::Down),
                b'C' => k(Key::Right),
                b'D' => k(Key::Left),
                b'H' => k(Key::Home),
                b'F' => k(Key::End),
                b'Z' => In::Named("shift+tab".into()),
                // Focus reports (mode 1004): the pane gained or lost focus.
                b'I' => In::Named("focus-in".into()),
                b'O' => In::Named("focus-out".into()),
                b'~' => match nums.first().copied().unwrap_or(0) {
                    1 | 7 => k(Key::Home),
                    4 | 8 => k(Key::End),
                    3 => k(Key::Delete),
                    5 => k(Key::PageUp),
                    6 => k(Key::PageDown),
                    _ => In::Skip,
                },
                _ => In::Skip,
            };
            return Parsed::Got(end + 1, got);
        }
        // Option (Alt) plus a key, sent as Escape first.
        let alt = Mods { alt: true, ..Mods::default() };
        return match b[1] {
            0x7f | 0x08 => Parsed::Got(2, In::Key(Key::Backspace, alt)),
            b'b' => Parsed::Got(2, In::Key(Key::Left, alt)),
            b'f' => Parsed::Got(2, In::Key(Key::Right, alt)),
            _ => Parsed::Got(1, In::Named("escape".into())),
        };
    }
    let none = Mods::default();
    match b[0] {
        b'\r' | b'\n' => Parsed::Got(1, In::Key(Key::Enter, none)),
        b'\t' => Parsed::Got(1, In::Key(Key::Tab, none)),
        0x7f | 0x08 => Parsed::Got(1, In::Key(Key::Backspace, none)),
        c @ 0x01..=0x1a => Parsed::Got(1, ctrl_letter((b'a' + c - 1) as char, Mods { ctrl: true, ..none })),
        c if c < 0x20 => Parsed::Got(1, In::Skip),
        _ => {
            // As much text as is whole UTF-8.
            let s = match std::str::from_utf8(b) {
                Ok(s) => s,
                Err(e) if e.valid_up_to() > 0 => std::str::from_utf8(&b[..e.valid_up_to()]).unwrap_or(""),
                Err(e) if e.error_len().is_none() => return Parsed::Wait,
                Err(_) => return Parsed::Got(1, In::Skip),
            };
            let n: usize = s.char_indices().take_while(|(_, ch)| !ch.is_control()).last()
                .map_or(0, |(i, ch)| i + ch.len_utf8());
            if n == 0 { return Parsed::Got(1, In::Skip); }
            Parsed::Got(n, In::Key(Key::Text(s[..n].to_string()), none))
        }
    }
}

fn find(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}
