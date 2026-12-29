//! One key vocabulary for the global and the window-scoped input paths.
//!
//! A chord is parsed and resolved completely before any event exists, so an
//! unknown name is refused with nothing sent.

/// Split `ctrl+shift+a`. A literal plus is the last key: `ctrl++`, `+` or `ctrl+plus`.
pub fn split(spec: &str) -> Result<Vec<&str>, String> {
    let trimmed = spec.trim();
    if trimmed.is_empty() {
        return Err("no key was given".into());
    }
    if trimmed == "+" {
        return Ok(vec!["+"]);
    }
    let (head, plus) = match trimmed.strip_suffix('+') {
        None => (trimmed, false),
        Some(rest) => match rest.trim_end().strip_suffix('+') {
            Some(head) => (head, true),
            None => return Err(format!("'{trimmed}' ends without a key; write the plus key as 'plus'")),
        },
    };
    let mut parts: Vec<&str> = head.split('+').map(str::trim).collect();
    if parts.iter().any(|part| part.is_empty()) {
        return Err(format!("'{trimmed}' has an empty part; write the plus key as 'plus'"));
    }
    if plus {
        parts.push("+");
    }
    Ok(parts)
}

/// Punctuation that callers may spell by name.
pub fn punctuation(name: &str) -> Option<char> {
    Some(match name {
        "plus" => '+',
        "minus" => '-',
        "equal" => '=',
        "bracketleft" | "bracket_l" | "l_bracket" => '[',
        "bracketright" | "bracket_r" | "r_bracket" => ']',
        "backslash" => '\\',
        "semicolon" | "semi" => ';',
        "quote" => '\'',
        "grave" => '`',
        "comma" => ',',
        "period" => '.',
        "slash" => '/',
        _ => return None,
    })
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct Modifiers {
    pub cmd: bool,
    pub ctrl: bool,
    pub alt: bool,
    pub shift: bool,
}

impl Modifiers {
    fn set(&mut self, name: &str) -> bool {
        let base = name
            .strip_suffix("_l")
            .or_else(|| name.strip_suffix("_r"))
            .or_else(|| name.strip_prefix("l_"))
            .or_else(|| name.strip_prefix("r_"))
            .unwrap_or(name);
        match base {
            "cmd" | "command" | "super" | "meta" | "win" => self.cmd = true,
            "ctrl" | "control" => self.ctrl = true,
            "alt" | "option" | "opt" => self.alt = true,
            "shift" => self.shift = true,
            _ => return false,
        }
        true
    }
    pub fn any(self) -> bool {
        self.cmd || self.ctrl || self.alt || self.shift
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Key {
    Character(char),
    /// Position on the keyboard that does not depend on the layout.
    Code(u16),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Chord {
    pub modifiers: Modifiers,
    pub key: Key,
}

pub const RETURN: u16 = 36;
pub const TAB: u16 = 48;
pub const ESCAPE: u16 = 53;

fn named_code(name: &str) -> Option<u16> {
    Some(match name {
        "return" | "enter" => RETURN,
        "kp_enter" => 76,
        "tab" => TAB,
        "space" => 49,
        "backspace" => 51,
        "delete" | "del" => 117,
        "escape" | "esc" => ESCAPE,
        "home" => 115,
        "end" => 119,
        "page_up" | "pageup" | "prior" => 116,
        "page_down" | "pagedown" | "next" => 121,
        "left" => 123,
        "right" => 124,
        "down" => 125,
        "up" => 126,
        "f1" => 122, "f2" => 120, "f3" => 99, "f4" => 118, "f5" => 96, "f6" => 97, "f7" => 98,
        "f8" => 100, "f9" => 101, "f10" => 109, "f11" => 103, "f12" => 111, "f13" => 105,
        "f14" => 107, "f15" => 113, "f16" => 106, "f17" => 64, "f18" => 79, "f19" => 80, "f20" => 90,
        "kp_0" => 82, "kp_1" => 83, "kp_2" => 84, "kp_3" => 85, "kp_4" => 86, "kp_5" => 87,
        "kp_6" => 88, "kp_7" => 89, "kp_8" => 91, "kp_9" => 92, "kp_decimal" => 65,
        "kp_multiply" => 67, "kp_add" => 69, "kp_divide" => 75, "kp_subtract" => 78,
        _ => return None,
    })
}

/// Parse a chord for one window: any number of modifiers and exactly one key.
pub fn parse(spec: &str) -> Result<Chord, String> {
    let parts = split(spec)?;
    let (last, modifiers_text) = parts.split_last().expect("split returns at least one part");
    let mut modifiers = Modifiers::default();
    for part in modifiers_text {
        if !modifiers.set(&part.to_ascii_lowercase()) {
            return Err(format!("'{part}' is not a modifier; use cmd, ctrl, alt or shift before one key"));
        }
    }
    let name = last.to_ascii_lowercase();
    if Modifiers::default().set(&name) {
        return Err(format!("'{}' has only modifiers; add one key", spec.trim()));
    }
    if let Some(code) = named_code(&name) {
        return Ok(Chord { modifiers, key: Key::Code(code) });
    }
    let mut characters = last.chars();
    let character = match (punctuation(&name), characters.next(), characters.next()) {
        (Some(character), _, _) => character,
        (None, Some(character), None) => character,
        _ => return Err(format!("'{last}' is not a key name; use one character or a name such as return, tab, escape, backspace, delete, up, page_down or f5")),
    };
    // `cmd+S` means the S key; a lone `S` means the capital letter.
    let lower = character.to_lowercase().next().unwrap_or(character);
    if lower != character {
        modifiers.shift |= !modifiers.any();
    }
    Ok(Chord { modifiers, key: Key::Character(lower) })
}

/// One entry of the active keyboard layout.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LayoutKey {
    pub code: u16,
    pub shift: bool,
    pub alt: bool,
    pub character: char,
}

const US_LETTERS: &[(char, u16)] = &[
    ('a', 0), ('s', 1), ('d', 2), ('f', 3), ('h', 4), ('g', 5), ('z', 6), ('x', 7), ('c', 8), ('v', 9),
    ('b', 11), ('q', 12), ('w', 13), ('e', 14), ('r', 15), ('y', 16), ('t', 17), ('1', 18), ('2', 19),
    ('3', 20), ('4', 21), ('6', 22), ('5', 23), ('=', 24), ('9', 25), ('7', 26), ('-', 27), ('8', 28),
    ('0', 29), (']', 30), ('o', 31), ('u', 32), ('[', 33), ('i', 34), ('p', 35), ('l', 37), ('j', 38),
    ('\'', 39), ('k', 40), (';', 41), ('\\', 42), (',', 43), ('/', 44), ('n', 45), ('m', 46), ('.', 47),
    ('`', 50),
];

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KeyEvent {
    pub code: u16,
    pub modifiers: Modifiers,
    /// Text carried by the event; absent for named keys.
    pub characters: Option<String>,
    /// Character to look up among the application's menu shortcuts.
    pub menu_key: Option<char>,
}

/// Find the physical key on the active layout. An empty layout (it could not be
/// read) falls back to US positions.
pub fn resolve(chord: &Chord, layout: &[LayoutKey]) -> Result<KeyEvent, String> {
    let character = match chord.key {
        Key::Code(code) => {
            return Ok(KeyEvent { code, modifiers: chord.modifiers, characters: None, menu_key: None })
        }
        Key::Character(character) => character,
    };
    let found = position(character, layout);
    let mut modifiers = chord.modifiers;
    let code = match found {
        Some(key) => {
            modifiers.shift |= key.shift;
            modifiers.alt |= key.alt;
            key.code
        }
        // Shortcuts on a non-Latin layout keep their US position.
        None if layout.is_empty() || modifiers.cmd || modifiers.ctrl => us_position(character)
            .ok_or_else(|| format!("'{character}' is not on the active keyboard layout"))?,
        None => return Err(format!("'{character}' is not on the active keyboard layout; send it with the type action")),
    };
    let text: String = if chord.modifiers.shift { character.to_uppercase().collect() } else { character.to_string() };
    Ok(KeyEvent { code, modifiers, characters: Some(text), menu_key: Some(character) })
}

/// Find one character on the layout, preferring the fewest modifiers.
pub fn position(character: char, layout: &[LayoutKey]) -> Option<LayoutKey> {
    layout
        .iter()
        .filter(|key| key.character == character)
        .min_by_key(|key| (key.shift as u8 + key.alt as u8 * 2, key.code))
        .copied()
}

pub fn us_position(character: char) -> Option<u16> {
    US_LETTERS.iter().find(|(candidate, _)| *candidate == character).map(|(_, code)| *code)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn italian() -> Vec<LayoutKey> {
        let key = |code, shift, alt, character| LayoutKey { code, shift, alt, character };
        vec![
            key(1, false, false, 's'), key(1, true, false, 'S'), key(43, false, false, ','), key(43, true, false, ';'),
            key(33, false, true, '['), key(33, false, false, 'è'), key(44, false, false, '-'), key(30, false, false, '+'),
        ]
    }

    #[test]
    fn a_literal_plus_is_never_dropped() {
        assert_eq!(split("ctrl++").unwrap(), ["ctrl", "+"]);
        assert_eq!(split("ctrl + +").unwrap(), ["ctrl", "+"]);
        assert_eq!(split("+").unwrap(), ["+"]);
        assert_eq!(parse("cmd+plus").unwrap(), parse("cmd++").unwrap());
        assert!(split("ctrl+").is_err());
        assert!(split("ctrl+++").is_err());
        assert!(split("  ").is_err());
    }

    #[test]
    fn unknown_parts_are_named_before_anything_is_sent() {
        assert!(parse("hyper+s").unwrap_err().contains("'hyper' is not a modifier"));
        assert!(parse("cmd+bogus").unwrap_err().contains("'bogus' is not a key name"));
        assert!(parse("cmd+shift").unwrap_err().contains("only modifiers"));
        assert!(parse("a+b").unwrap_err().contains("'a' is not a modifier"));
        assert!(parse("insert").is_err());
    }

    #[test]
    fn both_paths_accept_the_same_modifier_names() {
        for (left, right) in [("meta+s", "cmd+s"), ("win+s", "super+s"), ("option+s", "alt+s"), ("opt+s", "alt_l+s"), ("control_r+s", "ctrl+s"), ("cmd + s", "cmd+s")] {
            assert_eq!(parse(left).unwrap(), parse(right).unwrap(), "{left}");
        }
    }

    #[test]
    fn capital_letters_mean_shift_only_without_other_modifiers() {
        assert!(parse("S").unwrap().modifiers.shift);
        assert!(!parse("cmd+S").unwrap().modifiers.shift);
        assert!(!parse("s").unwrap().modifiers.shift);
    }

    #[test]
    fn characters_follow_the_active_layout() {
        // On this layout ';' is Shift and the comma key, not the US ';' key.
        let event = resolve(&parse("ctrl+;").unwrap(), &italian()).unwrap();
        assert_eq!((event.code, event.modifiers.shift, event.modifiers.ctrl), (43, true, true));
        assert_eq!(event.characters.as_deref(), Some(";"));
        let bracket = resolve(&parse("cmd+[").unwrap(), &italian()).unwrap();
        assert_eq!((bracket.code, bracket.modifiers.alt), (33, true));
        assert_eq!(resolve(&parse("cmd++").unwrap(), &italian()).unwrap().code, 30);
    }

    #[test]
    fn missing_characters_are_refused_or_keep_the_shortcut_position() {
        assert!(resolve(&parse("z").unwrap(), &italian()).is_err());
        assert_eq!(resolve(&parse("cmd+z").unwrap(), &italian()).unwrap().code, 6);
        assert_eq!(resolve(&parse("cmd+z").unwrap(), &[]).unwrap().code, 6);
        assert!(resolve(&parse("cmd+ж").unwrap(), &[]).is_err());
    }

    #[test]
    fn named_keys_do_not_depend_on_the_layout() {
        for (name, code) in [("Return", 36), ("esc", 53), ("page_down", 121), ("f13", 105), ("kp_9", 92)] {
            let event = resolve(&parse(name).unwrap(), &italian()).unwrap();
            assert_eq!((event.code, event.characters), (code, None), "{name}");
        }
        assert_eq!(resolve(&parse("shift+tab").unwrap(), &[]).unwrap().modifiers, Modifiers { shift: true, ..Default::default() });
    }
}
