//! The steps of one `computer_act` call: arguments, checks and choice of route.
//!
//! Everything here is pure. A step is checked before the first one runs, and a
//! route is chosen from what the element itself offers, never by trying one
//! route after another.

use crate::outcome::{Code, Effect, Refusal};
use crate::outline::{clean, is_toggle, Line, LineKind, NodeValue};
use serde::{Deserialize, Serialize};

pub const MAX_STEPS: usize = 20;
pub const MAX_TEXT_BYTES: usize = 16 * 1024;
pub const MAX_TIMEOUT_MS: u32 = 15_000;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Deserialize, Serialize, schemars::JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum StepAction {
    /// Activate a button, link, checkbox or menu entry.
    Press,
    /// Replace the whole value of a field, slider, checkbox or list.
    SetValue,
    /// Insert text at the cursor of a field.
    Type,
    /// Press one key or shortcut inside this window.
    Key,
    /// Choose a row, tab or list entry.
    Select,
    /// Select text inside a field.
    SelectText,
    /// Give an element the keyboard focus inside its application.
    Focus,
    /// Scroll the area around an element, or the main area.
    Scroll,
    /// Scroll until an element is in view.
    Reveal,
    /// Open the context menu of an element.
    ShowMenu,
    /// Run a command of the application's menu bar.
    Menu,
    /// Click an element or a point of the window.
    Click,
    /// Drag between two points of the window.
    Drag,
    /// Wait until a text, element or value appears or disappears.
    Wait,
    /// Run another action the element offers, by its native name.
    Perform,
}

impl StepAction {
    pub fn name(self) -> String {
        serde_json::to_value(self).ok().and_then(|value| value.as_str().map(str::to_string)).unwrap_or_default()
    }
}

#[derive(Debug, Clone, Deserialize, Serialize, schemars::JsonSchema)]
#[serde(deny_unknown_fields)]
pub struct Step {
    pub action: StepAction,
    /// Number shown by computer_observe.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub element: Option<u32>,
    /// set_value: the new value. select: the entry of a list. wait: the value
    /// the element must show. perform: the native action name.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<String>,
    /// type: the text. select_text: the exact text to select (all when absent).
    /// wait: text to look for in the window.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    /// key: for example "return", "cmd+s" or "shift+tab".
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub key: Option<String>,
    /// menu: titles from the menu bar down, for example ["File", "Save"].
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<Vec<String>>,
    /// scroll: up, down, left or right.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub direction: Option<String>,
    /// scroll: distance, 1-10000, default 300.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pixels: Option<u32>,
    /// click, drag: point in the window, in points from its top left corner.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub at: Option<[f64; 2]>,
    /// drag: end point.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to: Option<[f64; 2]>,
    /// click, drag: left (default), right or middle.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub button: Option<String>,
    /// click: 1-3, default 1.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub count: Option<u8>,
    /// wait: true to wait until it is no longer there.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gone: Option<bool>,
    /// wait: 100-15000, default 5000.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timeout_ms: Option<u32>,
}

fn invalid(message: impl Into<String>) -> Refusal {
    Refusal::new(Code::InvalidArguments, message)
}

impl Step {
    fn given(&self) -> Vec<&'static str> {
        [
            ("element", self.element.is_some()), ("value", self.value.is_some()), ("text", self.text.is_some()),
            ("key", self.key.is_some()), ("path", self.path.is_some()), ("direction", self.direction.is_some()),
            ("pixels", self.pixels.is_some()), ("at", self.at.is_some()), ("to", self.to.is_some()),
            ("button", self.button.is_some()), ("count", self.count.is_some()), ("gone", self.gone.is_some()),
            ("timeout_ms", self.timeout_ms.is_some()),
        ]
        .into_iter()
        .filter(|(_, given)| *given)
        .map(|(name, _)| name)
        .collect()
    }

    /// Refuse a missing, surplus or malformed argument before anything runs.
    pub fn validate(&self) -> Result<(), Refusal> {
        use StepAction::*;
        let (required, optional): (&[&str], &[&str]) = match self.action {
            Press | Focus | Reveal | ShowMenu => (&["element"], &[]),
            SetValue | Perform => (&["element", "value"], &[]),
            Type => (&["text"], &["element"]),
            Key => (&["key"], &["element"]),
            Select => (&["element"], &["value"]),
            SelectText => (&["element"], &["text"]),
            Scroll => (&["direction"], &["element", "pixels"]),
            Menu => (&["path"], &[]),
            Click => (&[], &["element", "at", "button", "count"]),
            Drag => (&["at", "to"], &["button"]),
            Wait => (&[], &["element", "text", "value", "gone", "timeout_ms"]),
        };
        let name = self.action.name();
        let given = self.given();
        if let Some(missing) = required.iter().find(|field| !given.contains(field)) {
            return Err(invalid(format!("{name} needs {missing}.")));
        }
        if let Some(extra) = given.iter().find(|field| !required.contains(field) && !optional.contains(field)) {
            return Err(invalid(format!("{name} does not use {extra}.")));
        }
        if [&self.value, &self.text].into_iter().flatten().any(|text| text.len() > MAX_TEXT_BYTES || text.contains('\0')) {
            return Err(invalid("Text is limited to 16 KiB per step and cannot contain a null character."));
        }
        if self.at.iter().chain(&self.to).flatten().any(|value| !value.is_finite() || *value < 0.0) {
            return Err(invalid("Points are measured from the top left corner of the window and cannot be negative."));
        }
        if self.button.as_deref().is_some_and(|button| !["left", "right", "middle"].contains(&button)) {
            return Err(invalid("button must be left, right or middle."));
        }
        if self.count.is_some_and(|count| !(1..=3).contains(&count)) {
            return Err(invalid("count must be from 1 to 3."));
        }
        match self.action {
            Type if self.text.as_deref() == Some("") => return Err(invalid("type needs a text that is not empty.")),
            Click if self.element.is_some() == self.at.is_some() => return Err(invalid("click needs either element or at.")),
            Key => {
                crate::chord::parse(self.key.as_deref().unwrap_or_default())
                    .map_err(|error| Refusal::new(Code::InvalidKey, format!("{error}. Nothing was sent.")))?;
            }
            Scroll => {
                crate::input::ScrollDirection::parse(self.direction.as_deref().unwrap_or_default())
                    .and_then(|_| crate::input::scroll_pixels(self.pixels))
                    .map_err(|_| invalid(format!("scroll needs direction up, down, left or right and pixels from 1 to {}.", crate::input::MAX_SCROLL_PIXELS)))?;
            }
            Menu if self.path.as_ref().is_some_and(|path| path.is_empty() || path.len() > 6 || path.iter().any(|title| title.trim().is_empty())) => {
                return Err(invalid("menu needs a path of 1 to 6 titles."))
            }
            Wait => self.condition()?.validate()?,
            _ => {}
        }
        Ok(())
    }

    pub fn condition(&self) -> Result<Condition, Refusal> {
        Ok(Condition { element: self.element, text: self.text.clone(), value: self.value.clone(), gone: self.gone, timeout_ms: self.timeout_ms })
    }
}

/// What `wait` looks for.
#[derive(Debug, Clone, Default, Deserialize, Serialize, schemars::JsonSchema)]
#[serde(deny_unknown_fields)]
pub struct Condition {
    /// Number of an element.
    #[serde(default)]
    pub element: Option<u32>,
    /// Text in the visible part of the window, ignoring case.
    #[serde(default)]
    pub text: Option<String>,
    /// Text the element must contain; needs element.
    #[serde(default)]
    pub value: Option<String>,
    /// Wait until it is no longer there.
    #[serde(default)]
    pub gone: Option<bool>,
    /// 100-15000, default 5000.
    #[serde(default)]
    pub timeout_ms: Option<u32>,
}

impl Condition {
    pub fn validate(&self) -> Result<(), Refusal> {
        let texts = [&self.text, &self.value];
        if texts.iter().any(|text| text.as_deref().is_some_and(|text| clean(text).is_empty())) {
            return Err(invalid("wait needs a text that is not empty."));
        }
        match (self.element, &self.text, &self.value) {
            (None, None, _) | (Some(_), Some(_), _) => return Err(invalid("wait needs either text or element.")),
            (None, _, Some(_)) => return Err(invalid("wait for a value needs element.")),
            _ => {}
        }
        if self.timeout_ms.is_some_and(|value| !(100..=MAX_TIMEOUT_MS).contains(&value)) {
            return Err(invalid(format!("timeout_ms must be from 100 to {MAX_TIMEOUT_MS}.")));
        }
        Ok(())
    }
    pub fn timeout(&self) -> std::time::Duration {
        std::time::Duration::from_millis(self.timeout_ms.unwrap_or(5_000) as u64)
    }
    pub fn met(&self, lines: &[Line]) -> bool {
        let contains = |line: &Line, text: &str| line.content().to_lowercase().contains(&clean(text).to_lowercase());
        let found = match (&self.text, self.element) {
            (Some(text), _) => lines.iter().any(|line| contains(line, text)),
            (None, element) => lines.iter().filter(|line| Some(line.key) == element && line.kind != LineKind::Text).any(|line| self.value.as_deref().map_or(true, |value| contains(line, value))),
        };
        found != self.gone.unwrap_or(false)
    }
    pub fn describe(&self) -> String {
        let subject = match (&self.text, self.element, &self.value) {
            (Some(text), _, _) => format!("the text '{}'", crate::outline::cut(&clean(text), 60)),
            (_, Some(element), Some(value)) => format!("'{}' in element {element}", crate::outline::cut(&clean(value), 60)),
            (_, element, _) => format!("element {}", element.unwrap_or_default()),
        };
        format!("{subject} {}", if self.gone.unwrap_or(false) { "is still there" } else { "did not appear" })
    }
}

/// One element, read just before acting on it.
#[derive(Debug, Clone, Default, PartialEq, Deserialize)]
#[serde(default)]
pub struct ElementState {
    pub key: u32,
    pub role: String,
    pub subrole: String,
    pub label: String,
    pub value: Option<NodeValue>,
    pub disabled: bool,
    pub focused: bool,
    pub selected: bool,
    pub secure: bool,
    pub actions: Vec<String>,
    pub settable: Vec<String>,
    pub minimum: Option<f64>,
    pub maximum: Option<f64>,
    /// Position and size in the window.
    pub frame: Option<[f64; 4]>,
}

impl ElementState {
    fn offers(&self, action: &str) -> bool {
        self.actions.iter().any(|name| name == action)
    }
    fn can_set(&self, attribute: &str) -> bool {
        self.settable.iter().any(|name| name == attribute)
    }
    fn is_list(&self) -> bool {
        matches!(self.role.as_str(), "AXPopUpButton" | "AXMenuButton")
    }
    fn single_line(&self) -> bool {
        matches!(self.role.as_str(), "AXTextField" | "AXComboBox")
    }
    fn on(&self) -> bool {
        matches!(self.value, Some(NodeValue::Number(value)) if value == 1.0)
    }
    pub fn text(&self) -> Option<&str> {
        match &self.value {
            Some(NodeValue::Text(text)) => Some(text),
            _ => None,
        }
    }
    /// Middle of the element, if it lies inside the window.
    pub fn center(&self, window: (f64, f64)) -> Option<[f64; 2]> {
        let [x, y, width, height] = self.frame?;
        let center = [x + width / 2.0, y + height / 2.0];
        (width >= 1.0 && height >= 1.0 && center[0] >= 0.0 && center[1] >= 0.0 && center[0] < window.0 && center[1] < window.1).then_some(center)
    }
    fn not_offered(&self, wanted: &str) -> Refusal {
        let mut offers: Vec<&str> = self.actions.iter().map(String::as_str).take(12).collect();
        if self.can_set("AXValue") {
            offers.push("set_value");
        }
        let list = if offers.is_empty() { "nothing".to_string() } else { offers.join(", ") };
        Refusal::new(Code::ActionNotOffered, format!("This element cannot do {wanted}. It offers: {list}."))
    }
}

/// The single native operation chosen for a step on an element.
#[derive(Debug, Clone, PartialEq)]
pub enum Plan {
    /// Nothing to do: the element already shows the requested state.
    Already,
    Perform(String),
    SetText(String),
    SetNumber(f64),
    SetFlag(&'static str),
    InsertText(String),
    SelectRange(usize, usize),
    /// Open the list and choose an entry of it.
    Choose(String),
    /// Focus the element, then send keyboard events to the process.
    TypeEvents,
    Click(&'static str),
}

fn switch_value(text: &str) -> Option<bool> {
    match text.trim().to_lowercase().as_str() {
        "on" | "true" | "1" | "yes" | "checked" => Some(true),
        "off" | "false" | "0" | "no" | "unchecked" => Some(false),
        _ => None,
    }
}

/// Choose the route for a step that acts on one element.
pub fn plan(step: &Step, element: &ElementState) -> Result<Plan, Refusal> {
    use StepAction::*;
    if element.disabled && !matches!(step.action, Reveal | SelectText) {
        return Err(Refusal::new(Code::ElementDisabled, "This element is disabled now. Something else in the window must change first."));
    }
    if element.secure && !matches!(step.action, Focus | Reveal) {
        return Err(Refusal::new(Code::SecureField, "This is a password field. The person at this computer has to fill it in."));
    }
    let value = step.value.as_deref().unwrap_or_default();
    match step.action {
        Press => Ok(if let Some(action) = ["AXPress", "AXPick", "AXConfirm", "AXOpen"].into_iter().find(|action| element.offers(action)) {
            Plan::Perform(action.into())
        } else if element.can_set("AXSelected") {
            Plan::SetFlag("AXSelected")
        } else {
            Plan::Click("left")
        }),
        SetValue if is_toggle(&element.role) || is_toggle(&element.subrole) => {
            let wanted = switch_value(value).ok_or_else(|| invalid("Set this element to on or off."))?;
            if wanted == element.on() {
                Ok(Plan::Already)
            } else if element.offers("AXPress") {
                Ok(Plan::Perform("AXPress".into()))
            } else {
                Err(element.not_offered("set_value"))
            }
        }
        SetValue if element.is_list() => choose(element, value),
        SetValue if !element.can_set("AXValue") => Err(element.not_offered("set_value")),
        SetValue if matches!(element.value, Some(NodeValue::Number(_))) => {
            let number: f64 = value.trim().parse().ok().filter(|number: &f64| number.is_finite()).ok_or_else(|| invalid("This element holds a number."))?;
            if element.minimum.is_some_and(|minimum| number < minimum) || element.maximum.is_some_and(|maximum| number > maximum) {
                return Err(invalid(format!("This element accepts numbers from {} to {}.", element.minimum.unwrap_or(f64::NEG_INFINITY), element.maximum.unwrap_or(f64::INFINITY))));
            }
            Ok(Plan::SetNumber(number))
        }
        SetValue => Ok(Plan::SetText(value.into())),
        Type => {
            let text = step.text.as_deref().unwrap_or_default();
            if element.single_line() && text.contains(['\n', '\r', '\t']) {
                return Err(invalid("This field holds one line. Send return or tab as a separate key step."));
            }
            if element.can_set("AXSelectedText") {
                Ok(Plan::InsertText(text.into()))
            } else if element.can_set("AXFocused") || element.focused {
                Ok(Plan::TypeEvents)
            } else {
                Err(element.not_offered("type"))
            }
        }
        Select if element.is_list() => choose(element, value),
        Select if element.role == "AXComboBox" && step.value.is_some() && element.can_set("AXValue") => Ok(Plan::SetText(value.into())),
        Select if step.value.is_some() => Err(invalid("Only a list has entries to select by value. Pass the number of the row or tab itself.")),
        Select if element.selected || (element.role == "AXRadioButton" && element.on()) => Ok(Plan::Already),
        Select if element.can_set("AXSelected") => Ok(Plan::SetFlag("AXSelected")),
        Select if element.offers("AXPress") => Ok(Plan::Perform("AXPress".into())),
        Select => Err(element.not_offered("select")),
        SelectText if !element.can_set("AXSelectedTextRange") => Err(element.not_offered("select_text")),
        SelectText => {
            let content = element.text().unwrap_or_default();
            match step.text.as_deref() {
                None => Ok(Plan::SelectRange(0, content.encode_utf16().count())),
                Some(text) => {
                    let selection = crate::advanced::TextSelection { start: None, length: None, text: Some(text.into()), prefix: None, suffix: None, mode: "text".into() };
                    let (start, length) = selection.range(content).map_err(|_| invalid("The text to select must appear exactly once in this element."))?;
                    Ok(Plan::SelectRange(start, length))
                }
            }
        }
        Focus if element.focused => Ok(Plan::Already),
        Focus if element.can_set("AXFocused") => Ok(Plan::SetFlag("AXFocused")),
        Focus => Err(element.not_offered("focus")),
        Reveal if element.offers("AXScrollToVisible") => Ok(Plan::Perform("AXScrollToVisible".into())),
        Reveal => Err(element.not_offered("reveal")),
        ShowMenu if element.offers("AXShowMenu") => Ok(Plan::Perform("AXShowMenu".into())),
        ShowMenu => Ok(Plan::Click("right")),
        Perform if element.offers(value) => Ok(Plan::Perform(value.into())),
        Perform => Err(element.not_offered(value)),
        _ => Err(invalid("This action does not work on an element.")),
    }
}

fn choose(element: &ElementState, value: &str) -> Result<Plan, Refusal> {
    if value.trim().is_empty() {
        return Err(invalid("Pass the entry to choose as value."));
    }
    if element.text().is_some_and(|current| clean(current).eq_ignore_ascii_case(&clean(value))) {
        return Ok(Plan::Already);
    }
    if element.can_set("AXValue") {
        return Ok(Plan::SetText(value.into()));
    }
    if element.offers("AXPress") {
        return Ok(Plan::Choose(value.into()));
    }
    Err(element.not_offered("select"))
}

/// Judge the effect from the element itself. `None` means it cannot tell, so
/// the caller compares the whole window instead.
pub fn effect(step: &Step, plan: &Plan, before: &ElementState, after: &ElementState) -> Option<Effect> {
    let changed = |confirmed: bool| {
        Some(if confirmed { Effect::Confirmed } else if before.value != after.value || before.selected != after.selected { Effect::Changed } else { Effect::NoneSeen })
    };
    match plan {
        Plan::Already => Some(Effect::Confirmed),
        Plan::SetText(text) | Plan::Choose(text) => changed(after.text().is_some_and(|value| clean(value).eq_ignore_ascii_case(&clean(text)))),
        Plan::SetNumber(number) => {
            let step = match (after.minimum, after.maximum) { (Some(low), Some(high)) => ((high - low) / 100.0).abs(), _ => 1e-6 };
            changed(matches!(after.value, Some(NodeValue::Number(value)) if (value - number).abs() <= step))
        }
        Plan::InsertText(text) => changed(before.value != after.value && after.text().is_some_and(|value| value.contains(text.as_str()))),
        Plan::TypeEvents => {
            let text = step.text.as_deref().unwrap_or_default();
            (before.value != after.value).then(|| if after.text().is_some_and(|value| value.contains(text)) { Effect::Confirmed } else { Effect::Changed })
        }
        Plan::SetFlag("AXFocused") => Some(if after.focused { Effect::Confirmed } else { Effect::NoneSeen }),
        Plan::SetFlag(_) => changed(after.selected),
        Plan::Perform(_) if step.action == StepAction::SetValue => changed(after.on() != before.on()),
        Plan::Perform(_) if step.action == StepAction::Select => changed(after.selected || after.on()),
        Plan::SelectRange(..) | Plan::Perform(_) | Plan::Click(_) => None,
    }
}

/// New position of a scroll bar, from 0 to 1, for a distance in points.
pub fn scroll_position(value: f64, pixels: f64, content: f64, viewport: f64) -> Option<f64> {
    let hidden = content - viewport;
    (hidden >= 1.0 && value.is_finite()).then(|| (value + pixels / hidden).clamp(0.0, 1.0))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn step(value: serde_json::Value) -> Step {
        serde_json::from_value(value).unwrap()
    }
    fn element(role: &str, change: impl FnOnce(&mut ElementState)) -> ElementState {
        let mut element = ElementState { role: role.into(), ..Default::default() };
        change(&mut element);
        element
    }
    fn names(values: &[&str]) -> Vec<String> {
        values.iter().map(|value| value.to_string()).collect()
    }
    fn code(value: serde_json::Value) -> Code {
        step(value).validate().unwrap_err().code
    }

    #[test]
    fn a_step_names_what_is_missing_or_surplus() {
        let message = |value| step(value).validate().unwrap_err().message;
        assert_eq!(message(json!({"action": "press"})), "press needs element.");
        assert_eq!(message(json!({"action": "press", "element": 1, "text": "x"})), "press does not use text.");
        assert_eq!(message(json!({"action": "set_value", "element": 1})), "set_value needs value.");
        assert_eq!(code(json!({"action": "click"})), Code::InvalidArguments);
        assert_eq!(code(json!({"action": "click", "element": 1, "at": [1, 1]})), Code::InvalidArguments);
        assert_eq!(code(json!({"action": "click", "at": [-1, 1]})), Code::InvalidArguments);
        assert_eq!(code(json!({"action": "scroll", "direction": "down", "pixels": 0})), Code::InvalidArguments);
        assert_eq!(code(json!({"action": "menu", "path": []})), Code::InvalidArguments);
        assert!(serde_json::from_value::<Step>(json!({"action": "press", "element": 1, "force": true})).is_err());
        assert!(step(json!({"action": "set_value", "element": 1, "value": ""})).validate().is_ok());
    }

    #[test]
    fn an_unknown_key_is_refused_before_any_step_runs() {
        let refusal = step(json!({"action": "key", "key": "cmd+nothing"})).validate().unwrap_err();
        assert_eq!((refusal.code, refusal.sent), (Code::InvalidKey, crate::outcome::Sent::No));
        assert!(refusal.message.contains("'nothing'") && refusal.message.contains("Nothing was sent"));
        assert!(step(json!({"action": "key", "key": "shift+tab"})).validate().is_ok());
    }

    #[test]
    fn a_wait_needs_one_clear_subject() {
        for bad in [json!({}), json!({"text": " "}), json!({"text": "a", "element": 1}), json!({"value": "a", "text": "b"}), json!({"element": 1, "timeout_ms": 1}), json!({"element": 1, "timeout_ms": 60000})] {
            let mut value = bad.clone();
            value["action"] = json!("wait");
            assert_eq!(code(value), Code::InvalidArguments, "{bad}");
        }
    }

    #[test]
    fn wait_conditions_look_at_text_elements_and_values() {
        let line = |key, kind, head: &str, value: Option<&str>| Line { key, kind, level: 0, head: head.into(), value: value.map(str::to_string), flags: vec![] };
        let lines = [line(1, LineKind::Text, "Saved  at noon", None), line(2, LineKind::Control, "field To", Some("ann"))];
        let met = |value| serde_json::from_value::<Condition>(value).unwrap().met(&lines);
        assert!(met(json!({"text": "saved"})) && !met(json!({"text": "saving"})));
        assert!(!met(json!({"text": "saved", "gone": true})) && met(json!({"text": "saving", "gone": true})));
        assert!(met(json!({"element": 2})) && !met(json!({"element": 3})) && met(json!({"element": 3, "gone": true})));
        assert!(met(json!({"element": 2, "value": "ANN"})) && !met(json!({"element": 2, "value": "bob"})));
        assert_eq!(serde_json::from_value::<Condition>(json!({"text": "Saved", "gone": true})).unwrap().describe(), "the text 'Saved' is still there");
    }

    #[test]
    fn accessibility_is_chosen_whenever_the_element_offers_it() {
        let press = step(json!({"action": "press", "element": 1}));
        assert_eq!(plan(&press, &element("AXButton", |e| e.actions = names(&["AXShowMenu", "AXPress"]))).unwrap(), Plan::Perform("AXPress".into()));
        assert_eq!(plan(&press, &element("AXRow", |e| e.settable = names(&["AXSelected"]))).unwrap(), Plan::SetFlag("AXSelected"));
        assert_eq!(plan(&press, &element("AXGroup", |_| {})).unwrap(), Plan::Click("left"));
        assert_eq!(plan(&press, &element("AXButton", |e| e.disabled = true)).unwrap_err().code, Code::ElementDisabled);
    }

    #[test]
    fn values_are_set_according_to_what_the_element_holds() {
        let set = |value: &str| step(json!({"action": "set_value", "element": 1, "value": value}));
        let field = element("AXTextField", |e| { e.settable = names(&["AXValue"]); e.value = Some(NodeValue::Text("old".into())); });
        assert_eq!(plan(&set("12"), &field).unwrap(), Plan::SetText("12".into()));
        let slider = element("AXSlider", |e| { e.settable = names(&["AXValue"]); e.value = Some(NodeValue::Number(1.0)); e.minimum = Some(0.0); e.maximum = Some(10.0); });
        assert_eq!(plan(&set("4.5"), &slider).unwrap(), Plan::SetNumber(4.5));
        assert_eq!(plan(&set("11"), &slider).unwrap_err().code, Code::InvalidArguments);
        assert_eq!(plan(&set("high"), &slider).unwrap_err().code, Code::InvalidArguments);
        let check = element("AXCheckBox", |e| { e.actions = names(&["AXPress"]); e.value = Some(NodeValue::Number(1.0)); });
        assert_eq!(plan(&set("on"), &check).unwrap(), Plan::Already);
        assert_eq!(plan(&set("off"), &check).unwrap(), Plan::Perform("AXPress".into()));
        assert_eq!(plan(&set("maybe"), &check).unwrap_err().code, Code::InvalidArguments);
        let password = element("AXTextField", |e| { e.secure = true; e.settable = names(&["AXValue", "AXSelectedText"]); });
        assert_eq!(plan(&set("x"), &password).unwrap_err().code, Code::SecureField);
        assert_eq!(plan(&step(json!({"action": "perform", "element": 1, "value": "AXConfirm"})), &password).unwrap_err().code, Code::SecureField);
        assert_eq!(plan(&step(json!({"action": "type", "element": 1, "text": "x"})), &password).unwrap_err().code, Code::SecureField);
        let refusal = plan(&set("x"), &element("AXButton", |e| e.actions = names(&["AXPress"]))).unwrap_err();
        assert!(refusal.code == Code::ActionNotOffered && refusal.message.contains("AXPress"));
    }

    #[test]
    fn typing_prefers_insertion_and_falls_back_to_events_only_when_not_offered() {
        let typed = step(json!({"action": "type", "element": 1, "text": "hi"}));
        let field = |settable: &[&str]| element("AXTextField", |e| e.settable = names(settable));
        assert_eq!(plan(&typed, &field(&["AXSelectedText", "AXFocused"])).unwrap(), Plan::InsertText("hi".into()));
        assert_eq!(plan(&typed, &field(&["AXFocused"])).unwrap(), Plan::TypeEvents);
        assert_eq!(plan(&typed, &field(&[])).unwrap_err().code, Code::ActionNotOffered);
        let lines = step(json!({"action": "type", "element": 1, "text": "a\nb"}));
        assert_eq!(plan(&lines, &field(&["AXSelectedText"])).unwrap_err().code, Code::InvalidArguments);
        assert!(plan(&lines, &element("AXTextArea", |e| e.settable = names(&["AXSelectedText"]))).is_ok());
    }

    #[test]
    fn lists_are_chosen_by_entry_and_rows_by_number() {
        let entry = step(json!({"action": "select", "element": 1, "value": "High"}));
        let popup = element("AXPopUpButton", |e| { e.actions = names(&["AXPress"]); e.value = Some(NodeValue::Text("Low".into())); });
        assert_eq!(plan(&entry, &popup).unwrap(), Plan::Choose("High".into()));
        assert_eq!(plan(&step(json!({"action": "select", "element": 1, "value": "low"})), &popup).unwrap(), Plan::Already);
        assert_eq!(plan(&step(json!({"action": "select", "element": 1})), &popup).unwrap_err().code, Code::InvalidArguments);
        let row = element("AXRow", |e| e.settable = names(&["AXSelected"]));
        assert_eq!(plan(&step(json!({"action": "select", "element": 1})), &row).unwrap(), Plan::SetFlag("AXSelected"));
        assert_eq!(plan(&entry, &row).unwrap_err().code, Code::InvalidArguments);
    }

    #[test]
    fn text_selection_is_exact_and_counts_utf16_units() {
        let field = element("AXTextArea", |e| { e.settable = names(&["AXSelectedTextRange"]); e.value = Some(NodeValue::Text("a🌞b b".into())); });
        assert_eq!(plan(&step(json!({"action": "select_text", "element": 1})), &field).unwrap(), Plan::SelectRange(0, 6));
        assert_eq!(plan(&step(json!({"action": "select_text", "element": 1, "text": "🌞"})), &field).unwrap(), Plan::SelectRange(1, 2));
        assert!(plan(&step(json!({"action": "select_text", "element": 1, "text": "b"})), &field).is_err());
    }

    #[test]
    fn only_the_element_itself_confirms_an_effect() {
        let text = |value: &str| element("AXTextField", |e| e.value = Some(NodeValue::Text(value.into())));
        let set = step(json!({"action": "set_value", "element": 1, "value": "new"}));
        let plan_set = Plan::SetText("new".into());
        assert_eq!(effect(&set, &plan_set, &text("old"), &text("new")), Some(Effect::Confirmed));
        assert_eq!(effect(&set, &plan_set, &text("old"), &text("old")), Some(Effect::NoneSeen));
        assert_eq!(effect(&set, &plan_set, &text("old"), &text("n-e-w")), Some(Effect::Changed));
        let typed = step(json!({"action": "type", "element": 1, "text": "hi"}));
        // Events may still be on their way: no change is not yet an answer.
        assert_eq!(effect(&typed, &Plan::TypeEvents, &text("a"), &text("a")), None);
        assert_eq!(effect(&typed, &Plan::TypeEvents, &text("a"), &text("ahi")), Some(Effect::Confirmed));
        let press = step(json!({"action": "press", "element": 1}));
        assert_eq!(effect(&press, &Plan::Perform("AXPress".into()), &text("a"), &text("a")), None);
    }

    #[test]
    fn scrolling_moves_by_the_distance_and_stops_at_the_ends() {
        assert_eq!(scroll_position(0.0, 300.0, 1200.0, 200.0), Some(0.3));
        assert_eq!(scroll_position(0.9, 300.0, 1200.0, 200.0), Some(1.0));
        assert_eq!(scroll_position(0.1, -300.0, 1200.0, 200.0), Some(0.0));
        assert_eq!(scroll_position(0.0, 300.0, 200.0, 200.0), None);
    }

    #[test]
    fn a_click_needs_the_element_inside_the_window() {
        let at = |frame| element("AXGroup", |e| e.frame = Some(frame)).center((500.0, 400.0));
        assert_eq!(at([10.0, 20.0, 100.0, 40.0]), Some([60.0, 40.0]));
        assert_eq!(at([10.0, 390.0, 100.0, 40.0]), None);
        assert_eq!(at([10.0, 20.0, 0.0, 0.0]), None);
    }
}
