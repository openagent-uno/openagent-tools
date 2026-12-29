//! Compact text outline of one window: only what a person could read or use.
//!
//! One line per element. A line that starts with a number can be acted on with
//! that number; `| ` is plain text and `# ` a heading. The functions here are
//! pure, so the whole policy is tested without a desktop.

use std::collections::{HashMap, HashSet};

const LABEL_CHARS: usize = 80;
const VALUE_CHARS: usize = 120;
const TEXT_CHARS: usize = 160;
const SHORT_CHARS: usize = 48;
const MAX_LEVEL: u8 = 3;

pub const DEFAULT_CHARS: usize = 2_000;
pub const MIN_CHARS: usize = 200;
pub const MAX_CHARS: usize = 20_000;

#[derive(Debug, Clone, PartialEq, serde::Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum NodeValue {
    /// Complete text, up to the reader's own bound.
    Text(String),
    Number(f64),
}

/// One accessibility element as it was read. Parents precede their children.
#[derive(Debug, Clone, Default, serde::Deserialize)]
#[serde(default)]
pub struct Node {
    pub key: u32,
    pub parent: Option<usize>,
    pub role: String,
    pub subrole: String,
    pub label: String,
    /// Developer identifier, shown only when a control has no other name.
    pub identifier: String,
    pub value: Option<NodeValue>,
    pub disabled: bool,
    pub focused: bool,
    pub selected: bool,
    pub expanded: Option<bool>,
    pub secure: bool,
    /// Characters selected in a focused text element.
    pub selection: usize,
    pub actions: Vec<String>,
    pub offscreen: bool,
    /// The value was longer than the reader's bound.
    pub value_cut: bool,
    /// Children left out because they are not in view.
    pub outside: usize,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LineKind {
    Control,
    Section,
    Heading,
    Text,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Line {
    pub key: u32,
    pub kind: LineKind,
    pub level: u8,
    /// Kind and name, for example `button Send`.
    pub head: String,
    pub value: Option<String>,
    pub flags: Vec<String>,
}

impl Line {
    fn indexed(&self) -> bool {
        matches!(self.kind, LineKind::Control | LineKind::Section)
    }
    /// The line without its number, used to compare two observations.
    pub fn content(&self) -> String {
        let mut text = match self.kind {
            LineKind::Text => format!("| {}", self.head),
            LineKind::Heading => format!("# {}", self.head),
            _ => self.head.clone(),
        };
        if let Some(value) = &self.value {
            text.push_str(" = ");
            text.push_str(if value.is_empty() { "(empty)" } else { value });
        }
        if !self.flags.is_empty() {
            text.push_str(&format!(" [{}]", self.flags.join(", ")));
        }
        text
    }
    pub fn render(&self) -> String {
        if self.indexed() { format!("{} {}", self.key, self.content()) } else { self.content() }
    }
    fn indented(&self) -> String {
        format!("{}{}", " ".repeat(self.level as usize), self.render())
    }
    fn shortened(&self) -> Line {
        let mut line = self.clone();
        line.head = cut(&line.head, SHORT_CHARS);
        line.value = line.value.map(|value| cut(&value, SHORT_CHARS));
        line
    }
}

/// Collapse white space so one element always stays on one line.
pub fn clean(text: &str) -> String {
    text.split(|c: char| c.is_whitespace() || c.is_control() || c == '\u{FFFC}')
        .filter(|part| !part.is_empty())
        .collect::<Vec<_>>()
        .join(" ")
}

/// Cut to a number of characters and say how many are missing.
pub fn cut(text: &str, limit: usize) -> String {
    let count = text.chars().count();
    if count <= limit {
        return text.to_string();
    }
    let kept: String = text.chars().take(limit).collect();
    format!("{}…(+{})", kept.trim_end(), count - limit)
}

fn kind_name(node: &Node) -> String {
    match (node.role.as_str(), node.subrole.as_str()) {
        (_, "AXSecureTextField") | ("AXSecureTextField", _) => "password".into(),
        (_, "AXSwitch") | (_, "AXToggle") => "switch".into(),
        (_, "AXTabButton") => "tab".into(),
        (_, "AXSearchField") => "search".into(),
        (_, "AXCloseButton") => "close button".into(),
        (_, "AXDialog") | (_, "AXSystemDialog") | (_, "AXApplicationDialog") => "dialog".into(),
        ("AXTextField", _) => "field".into(),
        ("AXTextArea", _) => "textarea".into(),
        ("AXPopUpButton", _) => "popup".into(),
        ("AXMenuButton", _) => "menu button".into(),
        ("AXRadioButton", _) => "radio".into(),
        ("AXIncrementor", _) => "stepper".into(),
        ("AXWebArea", _) => "page".into(),
        ("AXScrollArea", _) => "scroll area".into(),
        ("AXTabGroup", _) => "tabs".into(),
        ("AXDisclosureTriangle", _) => "disclosure".into(),
        ("AXProgressIndicator", _) | ("AXBusyIndicator", _) => "progress".into(),
        (role, _) => {
            let name = role.strip_prefix("AX").unwrap_or(role);
            let mut result = String::new();
            for (index, character) in name.chars().enumerate() {
                if character.is_uppercase() && index > 0 {
                    result.push(' ');
                }
                result.extend(character.to_lowercase());
            }
            if result.is_empty() { "element".into() } else { result }
        }
    }
}

const CONTROLS: &[&str] = &[
    "AXButton", "AXLink", "AXCheckBox", "AXRadioButton", "AXPopUpButton", "AXMenuButton", "AXComboBox",
    "AXTextField", "AXTextArea", "AXSecureTextField", "AXSlider", "AXIncrementor", "AXMenuItem",
    "AXDisclosureTriangle", "AXColorWell", "AXDateField", "AXTimeField", "AXDateTimeArea", "AXRow",
];
const SECTIONS: &[&str] = &[
    "AXSheet", "AXDrawer", "AXTable", "AXOutline", "AXList", "AXGrid", "AXBrowser", "AXTabGroup",
    "AXRadioGroup", "AXGroup", "AXWebArea", "AXToolbar", "AXScrollArea", "AXMenu",
];
/// Structure that never helps a reader.
const HIDDEN: &[&str] = &["AXScrollBar", "AXValueIndicator", "AXRuler", "AXRulerMarker", "AXGrowArea", "AXMatte", "AXSplitter", "AXColumn"];
/// Standard window buttons: reachable with a query, left out of the outline.
const WINDOW_BUTTONS: &[&str] = &["AXCloseButton", "AXMinimizeButton", "AXZoomButton", "AXFullScreenButton"];
const USE_ACTIONS: &[&str] = &["AXPress", "AXPick", "AXOpen", "AXConfirm", "AXIncrement"];

fn has_text_value(node: &Node) -> bool {
    matches!(node.role.as_str(), "AXTextField" | "AXTextArea" | "AXComboBox" | "AXSecureTextField")
}

pub fn is_control(node: &Node) -> bool {
    CONTROLS.contains(&node.role.as_str())
        || (node.role != "AXWindow" && node.role != "AXWebArea" && node.role != "AXScrollArea"
            && node.actions.iter().any(|action| USE_ACTIONS.contains(&action.as_str())))
}

pub fn is_toggle(role: &str) -> bool {
    matches!(role, "AXCheckBox" | "AXRadioButton" | "AXSwitch" | "AXToggle")
}

fn plain_text(node: &Node) -> String {
    match (&node.role[..], &node.value) {
        ("AXStaticText", Some(NodeValue::Text(value))) if !value.trim().is_empty() => clean(value),
        ("AXStaticText" | "AXImage", _) => clean(&node.label),
        _ => String::new(),
    }
}

fn format_number(value: f64) -> String {
    if value.fract().abs() < 1e-9 { format!("{value:.0}") } else { format!("{:.3}", value).trim_end_matches('0').to_string() }
}

/// Turn the elements of a window into lines, dropping what adds nothing.
pub fn lines(nodes: &[Node], everything: bool) -> Vec<Line> {
    let mut children: Vec<Vec<usize>> = vec![Vec::new(); nodes.len()];
    for (index, node) in nodes.iter().enumerate() {
        if let Some(parent) = node.parent {
            children[parent].push(index);
        }
    }
    let mut result: Vec<(Line, Option<usize>)> = Vec::new();
    let mut absorbed: HashSet<usize> = HashSet::new();
    // Level each node gives to its children.
    let mut levels: Vec<u8> = vec![0; nodes.len()];
    let mut dropped: Vec<bool> = vec![false; nodes.len()];
    for (index, node) in nodes.iter().enumerate() {
        let level = node.parent.map_or(0, |parent| levels[parent]);
        levels[index] = level;
        dropped[index] = node.parent.is_some_and(|parent| dropped[parent]) || HIDDEN.contains(&node.role.as_str());
        if dropped[index] || absorbed.contains(&index) {
            continue;
        }
        // The title bar repeats the title, which the result already carries.
        if node.role == "AXStaticText" && node.parent == Some(0) && nodes[0].role == "AXWindow" && plain_text(node) == clean(&nodes[0].label) {
            continue;
        }
        let window_button = WINDOW_BUTTONS.contains(&node.subrole.as_str());
        if window_button && !everything {
            continue;
        }
        let control = is_control(node);
        let own = clean(&node.label);
        let mut flags = Vec::new();
        let (kind, name, value) = if control {
            let inner = descendant_text(nodes, &children, index);
            let mut name = own.clone();
            if name.is_empty() && !has_text_value(node) {
                name = inner.iter().map(|(_, text)| text.as_str()).collect::<Vec<_>>().join(" | ");
                absorbed.extend(inner.iter().map(|(position, _)| *position));
            } else {
                // Text that only repeats the name, or the content of a field.
                absorbed.extend(inner.iter().filter(|(_, text)| has_text_value(node) || own.contains(text.as_str())).map(|(position, _)| *position));
            }
            if name.is_empty() && node.role == "AXRow" {
                // Cells that can be edited: the row reads as their content. The
                // cells themselves are listed on request.
                let cells = descendant_fields(nodes, &children, index);
                name = cells.iter().map(|(_, text)| text.as_str()).collect::<Vec<_>>().join(" | ");
                if !everything {
                    absorbed.extend(cells.iter().filter(|(position, _)| !nodes[*position].focused).map(|(position, _)| *position));
                }
            }
            if name.is_empty() {
                name = plain_text(node);
            }
            if name.is_empty() && matches!(node.role.as_str(), "AXRow" | "AXGroup" | "AXCell" | "AXImage" | "AXUnknown") {
                continue;
            }
            if name.is_empty() && !has_text_value(node) {
                name = if node.identifier.is_empty() { "(no name)".into() } else { format!("id:{}", clean(&node.identifier)) };
            }
            (LineKind::Control, name, control_value(node, &mut flags))
        } else if node.role == "AXHeading" {
            let inner = descendant_text(nodes, &children, index);
            let name = if own.is_empty() { inner.iter().map(|(_, text)| text.as_str()).collect::<Vec<_>>().join(" ") } else { own.clone() };
            absorbed.extend(inner.iter().map(|(position, _)| *position));
            if name.is_empty() {
                continue;
            }
            (LineKind::Heading, name, None)
        } else if !plain_text(node).is_empty() {
            let text = plain_text(node);
            // Runs of text inside one parent read as one sentence.
            if let Some((previous, parent)) = result.last_mut() {
                if node.role == "AXStaticText" && previous.kind == LineKind::Text && *parent == node.parent
                    && node.parent.is_some_and(|parent| nodes[parent].role != "AXWindow") && previous.flags.is_empty() && !node.offscreen
                {
                    previous.head = format!("{} {}", previous.head, text);
                    continue;
                }
            }
            let text = if node.role == "AXImage" { format!("image {text}") } else { text };
            if node.offscreen {
                flags.push("outside view".to_string());
            }
            (LineKind::Text, text, None)
        } else if matches!(node.role.as_str(), "AXProgressIndicator" | "AXBusyIndicator" | "AXLevelIndicator") {
            let value = match &node.value { Some(NodeValue::Number(value)) => Some(format_number(*value)), _ => None };
            let name = if own.is_empty() { kind_name(node) } else { format!("{} {own}", kind_name(node)) };
            (LineKind::Text, value.map_or(name.clone(), |value| format!("{name} {value}")), None)
        } else if node.role == "AXWindow" || (SECTIONS.contains(&node.role.as_str()) && (!own.is_empty() || node.outside > 0)) || node.role == "AXSheet" {
            if node.role == "AXWindow" {
                // The window is described by the result's own fields.
                continue;
            }
            if node.outside > 0 {
                flags.push(format!("{} more outside view", node.outside));
            }
            (LineKind::Section, own.clone(), None)
        } else {
            continue;
        };
        if matches!(kind, LineKind::Control | LineKind::Section) {
            if node.disabled { flags.push("disabled".into()); }
            if node.focused { flags.push("focused".into()); }
            if node.selection > 0 { flags.push(format!("{} characters selected", node.selection)); }
            if node.selected { flags.push("selected".into()); }
            match node.expanded { Some(true) => flags.push("expanded".into()), Some(false) => flags.push("collapsed".into()), None => {} }
            if node.offscreen { flags.push("outside view".into()); }
        }
        let head = match kind {
            LineKind::Text => name,
            LineKind::Heading => cut(&name, LABEL_CHARS),
            _ => format!("{} {}", kind_name(node), cut(&name, LABEL_CHARS)).trim_end().to_string(),
        };
        if kind == LineKind::Section {
            levels[index] = (level + 1).min(MAX_LEVEL);
        }
        result.push((Line { key: node.key, kind, level, head, value, flags }, node.parent));
    }
    let mut lines: Vec<Line> = result.into_iter().map(|(line, _)| line).collect();
    // A caption printed just before the control that already carries it.
    let mut index = 0;
    while index + 1 < lines.len() {
        let caption = lines[index].kind == LineKind::Text && lines[index + 1].kind == LineKind::Control
            && lines[index + 1].head.split_once(' ').is_some_and(|(_, name)| name == lines[index].head.trim_end_matches(':'));
        if caption { lines.remove(index); } else { index += 1; }
    }
    for line in &mut lines {
        if line.kind == LineKind::Text {
            line.head = cut(&line.head, TEXT_CHARS);
        }
    }
    lines
}

fn control_value(node: &Node, flags: &mut Vec<String>) -> Option<String> {
    if node.secure {
        flags.push("content hidden".into());
        return None;
    }
    let toggle = is_toggle(&node.role) || is_toggle(&node.subrole);
    match &node.value {
        Some(NodeValue::Number(value)) if toggle => {
            let selected = node.role == "AXRadioButton";
            flags.push(match (*value as i64, selected) {
                (0, false) => "off".into(),
                (1, false) => "on".into(),
                (0, true) => return None,
                (1, true) => "selected".into(),
                _ => "mixed".into(),
            });
            None
        }
        Some(NodeValue::Number(value)) => Some(format_number(*value)),
        Some(NodeValue::Text(value)) if has_text_value(node) => Some(cut(&clean(value), VALUE_CHARS)),
        Some(NodeValue::Text(value)) if !value.trim().is_empty() && clean(value) != clean(&node.label) && node.role != "AXStaticText" => Some(cut(&clean(value), VALUE_CHARS)),
        None if has_text_value(node) => Some(String::new()),
        _ => None,
    }
}

/// Text below a control, excluding what belongs to another control inside it.
fn descendant_text(nodes: &[Node], children: &[Vec<usize>], root: usize) -> Vec<(usize, String)> {
    let mut result = Vec::new();
    let mut stack: Vec<usize> = children[root].iter().rev().copied().collect();
    while let Some(index) = stack.pop() {
        let node = &nodes[index];
        if is_control(node) || HIDDEN.contains(&node.role.as_str()) {
            continue;
        }
        let text = plain_text(node);
        if !text.is_empty() {
            result.push((index, text));
        }
        stack.extend(children[index].iter().rev());
    }
    result
}

/// Text fields below a row, with their content.
fn descendant_fields(nodes: &[Node], children: &[Vec<usize>], root: usize) -> Vec<(usize, String)> {
    let mut result = Vec::new();
    let mut stack: Vec<usize> = children[root].iter().rev().copied().collect();
    while let Some(index) = stack.pop() {
        match &nodes[index].value {
            Some(NodeValue::Text(value)) if has_text_value(&nodes[index]) && !value.trim().is_empty() => result.push((index, clean(value))),
            _ => stack.extend(children[index].iter().rev()),
        }
    }
    result
}

/// Lines that contain every word of the query, ignoring case.
pub fn search(lines: &[Line], query: &str) -> Vec<Line> {
    let words: Vec<String> = query.split_whitespace().map(str::to_lowercase).collect();
    lines
        .iter()
        .filter(|line| {
            let text = line.content().to_lowercase();
            words.iter().all(|word| text.contains(word))
        })
        .map(|line| Line { level: 0, ..line.clone() })
        .collect()
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Rendered {
    pub text: String,
    /// Lines whose number the caller has now seen.
    pub shown: Vec<u32>,
    pub hidden_elements: usize,
    pub hidden_texts: usize,
    pub shortened: bool,
}

impl Rendered {
    pub fn truncated(&self) -> bool {
        self.hidden_elements + self.hidden_texts > 0 || self.shortened
    }
    pub fn notice(&self) -> Option<String> {
        if self.hidden_elements + self.hidden_texts > 0 {
            Some(format!(
                "Not shown for size: {} elements and {} texts. Use query to find one, element to read one part, or a larger max_chars.",
                self.hidden_elements, self.hidden_texts
            ))
        } else if self.shortened {
            Some("Long texts were shortened for size. Pass element to read one in full.".into())
        } else {
            None
        }
    }
}

/// Join rows into at most `limit` characters. Elements that can be used come
/// first, then text; the original order is kept in the output.
fn fit(rows: Vec<(LineKind, u32, String, String)>, limit: usize) -> Rendered {
    let size = |text: &String| text.chars().count() + 1;
    let total: usize = rows.iter().map(|(_, _, full, _)| size(full)).sum();
    let mut result = Rendered::default();
    let short_total: usize = rows.iter().map(|(_, _, _, short)| size(short)).sum();
    let use_short = total > limit + 1;
    result.shortened = use_short && short_total < total;
    let mut keep = vec![!use_short || short_total <= limit + 1; rows.len()];
    if use_short && short_total > limit + 1 {
        let mut left = limit;
        // Text keeps a quarter of the space even in a window full of controls.
        let text_size: usize = rows.iter().filter(|row| row.0 == LineKind::Text).map(|row| size(&row.3)).sum();
        let mut control_space = limit - text_size.min(limit / 4);
        for text_pass in [false, true] {
            for (index, (kind, _, _, short)) in rows.iter().enumerate() {
                if (*kind == LineKind::Text) != text_pass {
                    continue;
                }
                let cost = size(short);
                if cost > left || (!text_pass && cost > control_space) {
                    continue;
                }
                keep[index] = true;
                left -= cost;
                if !text_pass {
                    control_space -= cost;
                }
            }
        }
    }
    let mut output = Vec::new();
    for (keep, (kind, key, full, short)) in keep.into_iter().zip(rows) {
        if keep {
            output.push(if use_short { short } else { full });
            result.shown.push(key);
        } else if kind == LineKind::Text {
            result.hidden_texts += 1;
        } else {
            result.hidden_elements += 1;
        }
    }
    result.text = output.join("\n");
    result
}

pub fn render(lines: &[Line], limit: usize) -> Rendered {
    fit(lines.iter().map(|line| (line.kind, line.key, line.indented(), line.shortened().indented())).collect(), limit)
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Change {
    Added(Line),
    Removed(Line),
    Changed { before: Line, after: Line },
    /// The same content under a new number: the application rebuilt it.
    Renumbered { before: u32, after: Line },
}

/// What differs between two observations of the same window.
pub fn diff(before: &[Line], after: &[Line]) -> Vec<Change> {
    let old: HashMap<u32, &Line> = before.iter().map(|line| (line.key, line)).collect();
    let new: HashSet<u32> = after.iter().map(|line| line.key).collect();
    let mut gone: Vec<&Line> = before.iter().filter(|line| !new.contains(&line.key)).collect();
    let mut changes = Vec::new();
    for line in after {
        match old.get(&line.key) {
            Some(previous) if previous.content() == line.content() => {}
            Some(previous) => changes.push(Change::Changed { before: (*previous).clone(), after: line.clone() }),
            None => {
                let content = line.content();
                match gone.iter().position(|candidate| candidate.content() == content) {
                    Some(position) => {
                        let previous = gone.remove(position);
                        // Text has no number, so nothing changed for the reader.
                        if line.indexed() {
                            changes.push(Change::Renumbered { before: previous.key, after: line.clone() });
                        }
                    }
                    None => changes.push(Change::Added(line.clone())),
                }
            }
        }
    }
    changes.extend(gone.into_iter().map(|line| Change::Removed(line.clone())));
    changes
}

pub fn render_changes(changes: &[Change], limit: usize) -> Rendered {
    let rows = changes
        .iter()
        .map(|change| match change {
            Change::Added(line) => (line.kind, line.key, format!("+ {}", line.render()), format!("+ {}", line.shortened().render())),
            Change::Removed(line) => (LineKind::Text, line.key, format!("- {}", line.render()), format!("- {}", line.shortened().render())),
            Change::Changed { before, after } => {
                let was = if before.head != after.head {
                    format!(" (was {})", cut(&before.content(), SHORT_CHARS))
                } else if before.value != after.value {
                    let value = before.value.as_deref().unwrap_or("");
                    format!(" (was {})", if value.is_empty() { "empty".into() } else { cut(value, SHORT_CHARS) })
                } else {
                    String::new()
                };
                (after.kind, after.key, format!("~ {}{was}", after.render()), format!("~ {}", after.shortened().render()))
            }
            Change::Renumbered { before, after } => {
                (after.kind, after.key, format!("~ {} (was number {before})", after.render()), format!("~ {} (was number {before})", after.shortened().render()))
            }
        })
        .collect();
    fit(rows, limit)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn node(key: u32, parent: Option<usize>, role: &str, label: &str) -> Node {
        Node { key, parent, role: role.into(), label: label.into(), ..Default::default() }
    }
    fn text(key: u32, parent: usize, value: &str) -> Node {
        Node { value: Some(NodeValue::Text(value.into())), ..node(key, Some(parent), "AXStaticText", "") }
    }
    fn with(mut node: Node, change: impl FnOnce(&mut Node)) -> Node {
        change(&mut node);
        node
    }
    fn outline(nodes: &[Node]) -> String {
        render(&lines(nodes, false), 10_000).text
    }

    #[test]
    fn a_form_becomes_one_short_line_per_useful_element() {
        let nodes = vec![
            node(1, None, "AXWindow", "New message"),
            node(2, Some(0), "AXGroup", ""),
            text(3, 1, "To"),
            with(node(4, Some(1), "AXTextField", "To"), |n| { n.value = Some(NodeValue::Text("ann@example.test".into())); n.focused = true; n.selection = 4; }),
            with(node(5, Some(1), "AXTextField", "Subject"), |n| n.value = Some(NodeValue::Text(String::new()))),
            with(node(6, Some(1), "AXSecureTextField", "Code"), |n| n.secure = true),
            with(node(7, Some(1), "AXCheckBox", "Keep a copy"), |n| n.value = Some(NodeValue::Number(1.0))),
            with(node(8, Some(1), "AXButton", ""), |n| n.disabled = true),
            text(9, 7, "Send"),
            with(node(10, Some(0), "AXButton", ""), |n| n.subrole = "AXCloseButton".into()),
            node(11, Some(0), "AXScrollBar", ""),
            with(node(12, Some(10), "AXButton", "up"), |n| n.subrole = "AXDecrementArrow".into()),
        ];
        assert_eq!(outline(&nodes), "4 field To = ann@example.test [focused, 4 characters selected]\n5 field Subject = (empty)\n6 password Code [content hidden]\n7 check box Keep a copy [on]\n8 button Send [disabled]");
        assert!(render(&lines(&nodes, true), 10_000).text.contains("10 close button"));
    }

    #[test]
    fn rows_carry_their_cells_and_keep_inner_controls_usable() {
        let nodes = vec![
            node(1, None, "AXWindow", ""),
            with(node(2, Some(0), "AXTable", "Files"), |n| n.outside = 492),
            with(node(3, Some(1), "AXRow", ""), |n| n.selected = true),
            node(4, Some(2), "AXCell", ""),
            text(5, 3, "report.pdf"),
            node(6, Some(2), "AXCell", ""),
            text(7, 5, "12 KB"),
            node(8, Some(5), "AXButton", "Share"),
        ];
        assert_eq!(outline(&nodes), "2 table Files [492 more outside view]\n 3 row report.pdf | 12 KB [selected]\n 8 button Share");
    }

    #[test]
    fn a_row_of_editable_cells_reads_as_one_line_until_the_cells_are_asked_for() {
        let nodes = vec![
            node(1, None, "AXWindow", "Files"),
            text(2, 0, "Files"),
            node(3, Some(0), "AXRow", ""),
            with(node(4, Some(2), "AXTextField", ""), |n| n.value = Some(NodeValue::Text("Row 0".into()))),
            with(node(5, Some(2), "AXTextField", ""), |n| n.value = Some(NodeValue::Text("12 KB".into()))),
        ];
        assert_eq!(outline(&nodes), "3 row Row 0 | 12 KB");
        assert_eq!(render(&lines(&nodes, true), 1_000).text, "3 row Row 0 | 12 KB\n4 field = Row 0\n5 field = 12 KB");
    }

    #[test]
    fn unnamed_structure_is_dropped_and_text_runs_are_joined() {
        let nodes = vec![
            node(1, None, "AXWindow", ""),
            node(2, Some(0), "AXGroup", ""),
            node(3, Some(1), "AXGroup", ""),
            text(4, 2, "Total:"),
            text(5, 2, "12\n items"),
            node(6, Some(0), "AXHeading", "Summary"),
            node(7, Some(0), "AXImage", ""),
            node(8, Some(0), "AXRow", ""),
            with(node(9, Some(0), "AXButton", ""), |n| n.identifier = "refresh".into()),
            with(node(10, Some(0), "AXGroup", "Card"), |n| n.actions = vec!["AXPress".into()]),
        ];
        assert_eq!(outline(&nodes), "| Total: 12 items\n# Summary\n9 button id:refresh\n10 group Card");
    }

    #[test]
    fn text_that_adds_to_a_name_is_kept_and_field_content_is_not_repeated() {
        let nodes = vec![
            node(1, None, "AXWindow", ""),
            node(2, Some(0), "AXButton", "Open conversation"),
            text(3, 1, "See you at six"),
            text(4, 1, "Open conversation"),
            with(node(5, Some(0), "AXTextArea", "Reply"), |n| n.value = Some(NodeValue::Text("draft".into()))),
            text(6, 4, "draft"),
        ];
        assert_eq!(outline(&nodes), "2 button Open conversation\n| See you at six\n5 textarea Reply = draft");
    }

    #[test]
    fn an_ordinary_window_costs_a_few_hundred_tokens() {
        // 30 controls and 30 texts, about what a mail or settings window shows,
        // inside the nested groups that toolkits add around everything.
        let mut nodes = vec![node(1, None, "AXWindow", "")];
        for index in 0..30u32 {
            let base = nodes.len();
            nodes.push(node(index * 10 + 2, Some(0), "AXGroup", ""));
            nodes.push(node(index * 10 + 3, Some(base), "AXGroup", ""));
            nodes.push(text(index * 10 + 4, base + 1, "Some caption text"));
            nodes.push(node(index * 10 + 5, Some(base + 1), "AXButton", "Do something"));
            nodes.push(node(index * 10 + 6, Some(base + 1), "AXImage", ""));
        }
        let text = outline(&nodes);
        assert_eq!(text.lines().count(), 60);
        assert!(text.len() <= 1_600, "{} characters", text.len());
    }

    fn many(count: u32) -> Vec<Line> {
        let mut nodes = vec![node(1, None, "AXWindow", "")];
        for index in 0..count {
            nodes.push(node(index * 2 + 2, Some(0), "AXButton", &format!("Action number {index}")));
            nodes.push(node(index * 2 + 3, Some(0), "AXHeading", ""));
            nodes.push(text(index * 2 + 3, 0, &format!("Paragraph {index} {}", "word ".repeat(30))));
        }
        lines(&nodes, false)
    }

    #[test]
    fn size_is_bounded_with_an_explicit_notice_and_controls_first() {
        let lines = many(100);
        for limit in [MIN_CHARS, 600, DEFAULT_CHARS, 8_000] {
            let output = render(&lines, limit);
            assert!(output.text.chars().count() <= limit, "{limit}");
            assert_eq!(output.shown.len() + output.hidden_elements + output.hidden_texts, lines.len());
            assert!(output.truncated());
            let notice = output.notice().unwrap();
            assert!(notice.contains(&format!("{} elements", output.hidden_elements)) && notice.contains("max_chars"));
            assert!(output.text.contains("button Action number 0"));
        }
        // Text is not starved by a window full of buttons.
        assert!(render(&lines, 2_000).text.contains("| Paragraph 0"));
    }

    #[test]
    fn long_text_is_shortened_before_anything_is_left_out() {
        let lines = many(3);
        let full = render(&lines, 10_000);
        assert!(!full.truncated() && full.notice().is_none());
        let short = render(&lines, 260);
        assert_eq!((short.hidden_elements, short.hidden_texts, short.shortened), (0, 0, true));
        assert!(short.text.contains("…(+"));
        assert!(short.notice().unwrap().contains("shortened"));
    }

    #[test]
    fn search_matches_all_words_in_any_case() {
        let lines = many(20);
        let found = search(&lines, "ACTION 17");
        assert_eq!(found.len(), 1);
        assert_eq!(found[0].render(), "36 button Action number 17");
        assert!(search(&lines, "action nothing").is_empty());
    }

    #[test]
    fn a_diff_lists_only_what_changed() {
        let field = |value: &str, focused| with(node(4, Some(0), "AXTextField", "To"), |n| { n.value = Some(NodeValue::Text(value.into())); n.focused = focused; });
        let before = lines(&[node(1, None, "AXWindow", ""), text(2, 0, "Idle"), field("", false), node(5, Some(0), "AXButton", "Send")], false);
        let after = lines(&[node(1, None, "AXWindow", ""), text(2, 0, "Sending"), field("ann", true), node(9, Some(0), "AXButton", "Send"), node(10, Some(0), "AXButton", "Cancel")], false);
        let changes = diff(&before, &after);
        assert_eq!(render_changes(&changes, 1_000).text, "~ | Sending (was | Idle)\n~ 4 field To = ann [focused] (was empty)\n~ 9 button Send (was number 5)\n+ 10 button Cancel");
        assert!(diff(&after, &after).is_empty());
        let removed = diff(&after, &before[..1]);
        assert!(render_changes(&removed, 1_000).text.contains("- 10 button Cancel"));
    }

    #[test]
    fn text_rebuilt_with_the_same_content_is_not_a_change() {
        let before = lines(&[node(1, None, "AXWindow", ""), text(2, 0, "Same")], false);
        let after = lines(&[node(1, None, "AXWindow", ""), text(3, 0, "Same")], false);
        assert!(diff(&before, &after).is_empty());
    }

    #[test]
    fn changes_are_bounded_too() {
        let after = many(200);
        let output = render_changes(&diff(&[], &after), 500);
        assert!(output.text.chars().count() <= 500 && output.truncated());
    }

    #[test]
    fn white_space_and_unnamed_values_never_break_a_line() {
        assert_eq!(clean(" a\n\tb\u{FFFC}  c "), "a b c");
        assert_eq!(cut("abcdef", 3), "abc…(+3)");
        assert_eq!(cut("abc", 3), "abc");
        assert_eq!(format_number(42.0), "42");
        assert_eq!(format_number(0.25), "0.25");
    }
}
