//! Split text into native keyboard events. CoreGraphics documents no limit, but
//! some macOS versions keep only 20 UTF-16 units of an event's string, so longer
//! events can lose text without an error.

pub const MAX_EVENT_UNITS: usize = 20;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum TextPart {
    Text(String),
    Return,
    Tab,
}

fn joins_previous(previous: char, current: char) -> bool {
    let code = current as u32;
    let combining = matches!(code,
        0x0300..=0x036F | 0x0483..=0x0489 | 0x0591..=0x05BD | 0x0610..=0x061A | 0x064B..=0x065F
        | 0x093A..=0x094F | 0x0E31..=0x0E3A | 0x0E47..=0x0E4E | 0x1AB0..=0x1AFF | 0x1DC0..=0x1DFF
        | 0x20D0..=0x20FF | 0x3099..=0x309A | 0xFE00..=0xFE0F | 0xFE20..=0xFE2F
        | 0x1F3FB..=0x1F3FF | 0xE0020..=0xE007F | 0xE0100..=0xE01EF);
    combining || current == '\u{200D}' || previous == '\u{200D}'
}

/// Characters that a person sees as one: never split across two events unless a
/// single one is longer than an event can hold.
fn clusters(text: &str) -> Vec<&str> {
    let mut result = Vec::new();
    let mut start = 0;
    let mut previous: Option<char> = None;
    let mut flag_half = false;
    for (index, current) in text.char_indices() {
        let regional = matches!(current as u32, 0x1F1E6..=0x1F1FF);
        let second_flag_half = regional && flag_half;
        if let Some(before) = previous {
            if !second_flag_half && !joins_previous(before, current) {
                result.push(&text[start..index]);
                start = index;
            }
        }
        flag_half = regional && !second_flag_half;
        previous = Some(current);
    }
    if start < text.len() {
        result.push(&text[start..]);
    }
    result
}

fn push_text(parts: &mut Vec<TextPart>, text: &str) {
    let mut chunk = String::new();
    let mut units = 0;
    let mut add = |piece: &str, parts: &mut Vec<TextPart>| {
        let length = piece.encode_utf16().count();
        if units + length > MAX_EVENT_UNITS && !chunk.is_empty() {
            parts.push(TextPart::Text(std::mem::take(&mut chunk)));
            units = 0;
        }
        chunk.push_str(piece);
        units += length;
    };
    for cluster in clusters(text) {
        if cluster.encode_utf16().count() <= MAX_EVENT_UNITS {
            add(cluster, parts);
        } else {
            // A pathological cluster still never splits a surrogate pair.
            for character in cluster.chars() {
                add(character.encode_utf8(&mut [0; 4]), parts);
            }
        }
    }
    if !chunk.is_empty() {
        parts.push(TextPart::Text(chunk));
    }
}

/// Line breaks and tabs become their own keys: several applications drop them
/// from the string of an event.
pub fn parts(text: &str) -> Vec<TextPart> {
    let mut result = Vec::new();
    let mut start = 0;
    let bytes = text.as_bytes();
    let mut index = 0;
    while index < bytes.len() {
        let key = match bytes[index] {
            b'\n' | b'\r' => TextPart::Return,
            b'\t' => TextPart::Tab,
            _ => {
                index += 1;
                continue;
            }
        };
        push_text(&mut result, &text[start..index]);
        result.push(key);
        index += if bytes[index..].starts_with(b"\r\n") { 2 } else { 1 };
        start = index;
    }
    push_text(&mut result, &text[start..]);
    result
}

#[cfg(test)]
mod tests {
    use super::*;

    fn joined(parts: &[TextPart]) -> String {
        parts
            .iter()
            .map(|part| match part {
                TextPart::Text(text) => text.as_str(),
                TextPart::Return => "\n",
                TextPart::Tab => "\t",
            })
            .collect()
    }

    #[test]
    fn long_text_is_complete_and_every_event_stays_within_the_limit() {
        let text = "Good morning, please find attached the updated estimate for the second building.".repeat(4);
        let parts = parts(&text);
        assert_eq!(joined(&parts), text);
        assert!(parts.len() > 1);
        for part in &parts {
            let TextPart::Text(text) = part else { panic!("plain text only") };
            assert!(text.encode_utf16().count() <= MAX_EVENT_UNITS);
        }
    }

    #[test]
    fn surrogate_pairs_and_joined_characters_are_not_split() {
        // The pair would straddle units 20 and 21 if the text were cut blindly.
        let text = format!("{}🌞 fine", "a".repeat(19));
        assert_eq!(parts(&text)[0], TextPart::Text("a".repeat(19)));
        assert_eq!(joined(&parts(&text)), text);
        let accent = format!("{}e\u{301}x", "a".repeat(19));
        assert_eq!(parts(&accent)[0], TextPart::Text("a".repeat(19)));
        let family = "👨\u{200D}👩\u{200D}👧\u{200D}👦";
        let text = format!("{}{family}!", "a".repeat(15));
        assert_eq!(parts(&text), vec![TextPart::Text("a".repeat(15)), TextPart::Text(format!("{family}!"))]);
        let flags = "🇮🇹".repeat(6);
        for part in parts(&flags) {
            let TextPart::Text(text) = part else { unreachable!() };
            assert_eq!(text.chars().count() % 2, 0, "a flag was cut in half");
        }
    }

    #[test]
    fn a_cluster_longer_than_one_event_is_cut_between_characters() {
        let text = format!("e{}", "\u{301}".repeat(50));
        let parts = parts(&text);
        assert_eq!(joined(&parts), text);
        assert!(parts.iter().all(|part| matches!(part, TextPart::Text(text) if text.encode_utf16().count() <= MAX_EVENT_UNITS)));
    }

    #[test]
    fn line_breaks_and_tabs_are_separate_keys() {
        assert_eq!(
            parts("a\r\nb\tc\n"),
            vec![TextPart::Text("a".into()), TextPart::Return, TextPart::Text("b".into()), TextPart::Tab, TextPart::Text("c".into()), TextPart::Return]
        );
        assert!(parts("").is_empty());
    }
}
