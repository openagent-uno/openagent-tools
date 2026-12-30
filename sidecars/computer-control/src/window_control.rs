//! Observe and operate one window by its id, normally without the foreground.
//!
//! Element numbers stay valid while the application keeps the element, so one
//! observation serves several steps. A number is accepted only if this session
//! was shown it, and only while the element still reads the same.

use crate::native::Limits;
use crate::outcome::{Code, Effect, Refusal, Route};
use crate::outline::{self, Line, Node, NodeValue};
use crate::steps::{self, Condition, ElementState, Plan, Step, StepAction};
use serde::Deserialize;
use serde_json::{json, Value};
use std::collections::{HashMap, VecDeque};
use std::sync::atomic::AtomicBool;
use std::time::{Duration, Instant};

const OBSERVE_BUDGET: Duration = Duration::from_millis(2_500);
const READ_BUDGET: Duration = Duration::from_millis(1_500);
const SETTLE_BUDGET: Duration = Duration::from_millis(700);
const POLL: Duration = Duration::from_millis(120);
const DEFAULT_ACT_MS: u32 = 10_000;
const MAX_SESSIONS: usize = 32;
const KEPT_OBSERVATIONS: usize = 4;
const MAX_NODES: usize = 3_000;
const TEXT_LIMIT: usize = 20_000;

#[derive(Debug, Clone, Default, Deserialize, schemars::JsonSchema)]
#[serde(deny_unknown_fields)]
pub struct ObserveArgs {
    /// Window to read. Without it the open windows are listed.
    #[serde(default)]
    pub window_id: Option<u32>,
    /// Process that must own the window.
    #[serde(default)]
    pub pid: Option<u32>,
    /// Return only lines with all these words, also from parts out of view.
    #[serde(default)]
    pub query: Option<String>,
    /// Read only this element, with its complete text.
    #[serde(default)]
    pub element: Option<u32>,
    /// Earlier observation id: return only what changed since then.
    #[serde(default)]
    pub since: Option<String>,
    /// Include parts scrolled out of view.
    #[serde(default)]
    pub include_offscreen: bool,
    /// Size limit of the text, 200-20000, default 2000.
    #[serde(default)]
    pub max_chars: Option<u32>,
    /// Also return a picture of this window only, even when it is covered.
    #[serde(default)]
    pub image: bool,
    /// First wait until this is true.
    #[serde(default)]
    pub wait: Option<Condition>,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, schemars::JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum RouteChoice {
    /// Work in the background; refuse what needs the foreground.
    #[default]
    Background,
    /// Bring the window to the front first. This interrupts the person.
    Foreground,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, schemars::JsonSchema)]
#[serde(rename_all = "snake_case")]
pub enum After {
    /// What changed since the caller's last observation.
    #[default]
    Changes,
    /// The whole outline.
    Full,
    None,
}

#[derive(Debug, Clone, Deserialize, schemars::JsonSchema)]
#[serde(deny_unknown_fields)]
pub struct ActArgs {
    pub window_id: u32,
    /// Process that must own the window.
    #[serde(default)]
    pub pid: Option<u32>,
    /// 1-20 steps, run in order; the first failure stops the rest.
    #[schemars(length(min = 1, max = 20))]
    pub steps: Vec<Step>,
    #[serde(default)]
    pub route: RouteChoice,
    /// Limit for all steps, 500-15000, default 10000.
    #[serde(default)]
    pub timeout_ms: Option<u32>,
    /// What to return about the window afterwards.
    #[serde(default)]
    pub after: After,
    /// Size limit of that text, 200-20000, default 2000.
    #[serde(default)]
    pub max_chars: Option<u32>,
}

/// Native operations, replaceable so that the whole policy runs in tests.
pub trait Backend {
    fn call(&mut self, request: Value, limits: Limits) -> Result<Value, Refusal>;
    fn layout(&mut self) -> Vec<crate::chord::LayoutKey>;
    fn pause(&mut self, duration: Duration);
}

#[derive(Default)]
pub struct NativeBackend;

impl Backend for NativeBackend {
    #[cfg(target_os = "macos")]
    fn call(&mut self, request: Value, limits: Limits) -> Result<Value, Refusal> {
        crate::native::request(&request, limits)
    }
    #[cfg(not(target_os = "macos"))]
    fn call(&mut self, _: Value, _: Limits) -> Result<Value, Refusal> {
        Err(Refusal::new(
            Code::UnsupportedPlatform,
            "Reading and operating one window in the background works only on macOS. On this computer use computer_list_windows, computer_capture_window and the computer tool.",
        ))
    }
    fn layout(&mut self) -> Vec<crate::chord::LayoutKey> {
        #[cfg(target_os = "macos")]
        return crate::native::keyboard_layout();
        #[cfg(not(target_os = "macos"))]
        Vec::new()
    }
    fn pause(&mut self, duration: Duration) {
        std::thread::sleep(duration);
    }
}

pub fn supported() -> bool {
    cfg!(target_os = "macos")
}

#[derive(Debug, Clone, PartialEq)]
struct Seen {
    role: String,
    label: String,
    value: Option<NodeValue>,
}

#[derive(Default)]
struct Session {
    epoch: u64,
    seen: HashMap<u32, Seen>,
    observations: VecDeque<(u64, Vec<Line>)>,
    used: u64,
}

/// One reading of a window.
struct Reading {
    meta: Value,
    nodes: Vec<Node>,
    lines: Vec<Line>,
}

impl Reading {
    fn number(&self, name: &str) -> f64 {
        self.meta.get(name).and_then(Value::as_f64).unwrap_or(0.0)
    }
    fn flag(&self, name: &str) -> bool {
        truth(&self.meta[name])
    }
    fn complete(&self) -> bool {
        self.meta["partial"].is_null() && self.meta["unreadable"].as_u64().unwrap_or(0) == 0
    }
    /// Changes since `before`. What this reading missed is not reported as gone.
    fn changes_since(&self, before: &[Line]) -> Vec<outline::Change> {
        let mut changes = outline::diff(before, &self.lines);
        if !self.complete() {
            changes.retain(|change| !matches!(change, outline::Change::Removed(_)));
        }
        changes
    }
    /// The lines to compare with next time, including what this reading missed.
    fn baseline(&self, before: &[Line]) -> Vec<Line> {
        let mut lines = self.lines.clone();
        if !self.complete() {
            let read: std::collections::HashSet<u32> = lines.iter().map(|line| line.key).collect();
            lines.extend(before.iter().filter(|line| !read.contains(&line.key)).cloned());
        }
        lines
    }
    fn size(&self) -> (f64, f64) {
        (self.number("width"), self.number("height"))
    }
}

struct Target<'a> {
    scope: &'a str,
    window_id: u32,
    pid: Option<u32>,
}

impl Target<'_> {
    fn request(&self, op: &str) -> Value {
        json!({"op": op, "scope": self.scope, "window_id": self.window_id, "pid": self.pid})
    }
    fn key(&self) -> (String, u32) {
        (self.scope.to_string(), self.window_id)
    }
}

/// What one step did, before it is written as JSON.
struct Done {
    route: Route,
    effect: Effect,
    note: Option<String>,
}

pub struct WindowControl<B = NativeBackend> {
    backend: B,
    sessions: HashMap<(String, u32), Session>,
    counter: u64,
}

impl Default for WindowControl<NativeBackend> {
    fn default() -> Self {
        Self::new(NativeBackend)
    }
}

fn limit_chars(requested: Option<u32>) -> Result<usize, Refusal> {
    let value = requested.map_or(outline::DEFAULT_CHARS, |value| value as usize);
    if !(outline::MIN_CHARS..=outline::MAX_CHARS).contains(&value) {
        return Err(Refusal::new(Code::InvalidArguments, format!("max_chars must be from {} to {}.", outline::MIN_CHARS, outline::MAX_CHARS)));
    }
    Ok(value)
}

fn join_notices(notices: Vec<String>) -> Option<String> {
    (!notices.is_empty()).then(|| notices.join(" "))
}

impl<B: Backend> WindowControl<B> {
    pub fn new(backend: B) -> Self {
        Self { backend, sessions: HashMap::new(), counter: 0 }
    }

    pub fn observe(&mut self, args: &ObserveArgs, scope: &str, cancelled: &AtomicBool) -> Result<Value, Refusal> {
        let limit = limit_chars(args.max_chars)?;
        let query = args.query.as_deref().map(str::trim).filter(|query| !query.is_empty());
        if let Some(wait) = &args.wait {
            wait.validate()?;
        }
        let Some(window_id) = args.window_id else {
            if args.element.is_some() || args.since.is_some() || args.wait.is_some() || args.image {
                return Err(Refusal::new(Code::InvalidArguments, "Pass window_id. Without it only the open windows are listed."));
            }
            return self.list(args, query, limit, cancelled);
        };
        if args.since.is_some() && (query.is_some() || args.element.is_some() || args.include_offscreen) {
            return Err(Refusal::new(Code::InvalidArguments, "since compares the whole window; do not combine it with query, element or include_offscreen."));
        }
        let target = Target { scope, window_id, pid: args.pid };
        if let Some(element) = args.element {
            self.known(&target, element)?;
        }
        let mut missed = None;
        if let Some(wait) = &args.wait {
            let deadline = Instant::now() + wait.timeout();
            if !self.wait(&target, wait, Limits { cancelled, deadline })? {
                missed = Some(Refusal::new(Code::WaitTimeout, format!("{} within {} ms. The window is shown as it is now.", capital(&wait.describe()), wait.timeout().as_millis())));
            }
        }
        let limits = Limits { cancelled, deadline: Instant::now() + OBSERVE_BUDGET };
        let everything = args.include_offscreen || query.is_some();
        let reading = self.read(&target, args.element, everything, limits)?;
        let mut result = describe(&target, &reading);
        let mut notices = partial_notice(&reading);
        let shown = match (query, args.element, args.include_offscreen) {
            (Some(query), _, _) => {
                let found = outline::search(&reading.lines, query);
                if found.is_empty() {
                    notices.push(format!("Nothing in this window matches '{}'.", outline::cut(query, 60)));
                }
                result["matches"] = json!(found.len());
                outline::render(&found, limit)
            }
            (None, Some(_), _) => {
                // One element on request: its text is given in full first.
                let full = reading.nodes.first().and_then(|node| match &node.value { Some(NodeValue::Text(text)) => Some(text.as_str()), _ => None });
                if let Some(text) = full.filter(|text| !text.is_empty()) {
                    result["value"] = json!(outline::cut(text, limit));
                }
                outline::render(&reading.lines, limit)
            }
            (None, None, true) => outline::render(&reading.lines, limit),
            (None, None, false) => {
                let previous = args.since.as_deref().map(|id| self.observation(&target, id));
                let baseline = reading.baseline(previous.as_ref().and_then(|lines| lines.as_deref()).unwrap_or_default());
                let shown = match previous {
                    Some(Some(before)) => {
                        let changes = reading.changes_since(&before);
                        result["since"] = json!(args.since);
                        outline::render_changes(&changes, limit)
                    }
                    other => {
                        if other.is_some() {
                            notices.push("That observation is no longer kept, so this is the whole outline.".into());
                        }
                        outline::render(&reading.lines, limit)
                    }
                };
                result["observation"] = json!(self.record(&target, baseline));
                shown
            }
        };
        self.show(&target, &reading, &shown.shown);
        notices.extend(shown.notice());
        let changed_only = result.get("since").is_some();
        result["truncated"] = json!(shown.truncated() || !reading.meta["partial"].is_null());
        result[if changed_only { "changes" } else { "text" }] = json!(shown.text);
        if let Some(notice) = join_notices(notices) {
            result["notice"] = json!(notice);
        }
        if let Some(missed) = missed {
            result["ok"] = json!(false);
            result["code"] = json!(missed.code.as_str());
            result["message"] = json!(missed.message);
        }
        Ok(result)
    }

    fn list(&mut self, args: &ObserveArgs, query: Option<&str>, limit: usize, cancelled: &AtomicBool) -> Result<Value, Refusal> {
        let limits = Limits { cancelled, deadline: Instant::now() + OBSERVE_BUDGET };
        let found = self.backend.call(json!({"op": "list", "pid": args.pid, "include_offscreen": args.include_offscreen}), limits)?;
        let words: Vec<String> = query.unwrap_or_default().split_whitespace().map(str::to_lowercase).collect();
        let mut rows = Vec::new();
        let (mut size, mut hidden) = (0, 0);
        for window in found["windows"].as_array().into_iter().flatten() {
            let text = |name: &str| outline::cut(&outline::clean(window[name].as_str().unwrap_or("")), 80);
            let searched = format!("{} {}", text("app"), text("title")).to_lowercase();
            if !words.iter().all(|word| searched.contains(word)) || args.pid.is_some_and(|pid| window["pid"] != json!(pid)) {
                continue;
            }
            let row = json!({"window_id": window["window_id"], "pid": window["pid"], "app": text("app"), "title": text("title"),
                "size": [window["width"], window["height"]], "front": truth(&window["front"]), "on_screen": truth(&window["on_screen"])});
            let cost = row.to_string().len();
            if size + cost > limit.max(outline::DEFAULT_CHARS) * 2 {
                hidden += 1;
                continue;
            }
            size += cost;
            rows.push(row);
        }
        let mut result = json!({"ok": true, "windows": rows, "truncated": hidden > 0 || truth(&found["truncated"])});
        let mut notices = Vec::new();
        if hidden > 0 {
            notices.push(format!("Not shown for size: {hidden} windows. Use query with the application or title."));
        }
        if !truth(&found["titles_available"]) {
            notices.push("Titles are missing because macOS has granted neither Accessibility nor Screen Recording.".into());
        }
        if let Some(notice) = join_notices(notices) {
            result["notice"] = json!(notice);
        }
        Ok(result)
    }

    pub fn act(&mut self, args: &ActArgs, scope: &str, cancelled: &AtomicBool) -> Result<Value, Refusal> {
        let limit = limit_chars(args.max_chars)?;
        if args.steps.is_empty() || args.steps.len() > steps::MAX_STEPS {
            return Err(Refusal::new(Code::InvalidArguments, format!("steps must hold 1 to {} steps.", steps::MAX_STEPS)));
        }
        let timeout = args.timeout_ms.unwrap_or(DEFAULT_ACT_MS);
        if !(500..=steps::MAX_TIMEOUT_MS).contains(&timeout) {
            return Err(Refusal::new(Code::InvalidArguments, format!("timeout_ms must be from 500 to {}.", steps::MAX_TIMEOUT_MS)));
        }
        let target = Target { scope, window_id: args.window_id, pid: args.pid };
        for (index, step) in args.steps.iter().enumerate() {
            let checked = step.validate().and_then(|()| step.element.map_or(Ok(()), |element| self.known(&target, element).map(|_| ())));
            if let Err(refusal) = checked {
                return Err(Refusal { message: format!("Step {}: {} No step was run.", index + 1, refusal.message), ..refusal });
            }
        }
        let limits = Limits { cancelled, deadline: Instant::now() + Duration::from_millis(timeout as u64) };
        let front = self.front(limits)?;
        let mut before = self.read(&target, None, false, limits.within(READ_BUDGET))?;
        if args.route == RouteChoice::Foreground {
            self.call(&target, "activate", json!({}), limits.within(Duration::from_secs(3)))?;
        }
        let known = self.sessions.get(&target.key()).and_then(|session| session.observations.back()).map(|(_, lines)| lines.clone());
        let known = known.unwrap_or_else(|| before.lines.clone());
        let mut rows = Vec::new();
        let mut failed = false;
        for (index, step) in args.steps.iter().enumerate() {
            let mut row = json!({"step": index + 1, "action": step.action.name()});
            let outcome = limits.check().and_then(|()| self.step(&target, step, &mut before, args.route, limits));
            match outcome {
                Ok(done) => {
                    row["ok"] = json!(true);
                    row["effect"] = json!(done.effect.as_str());
                    if step.action != StepAction::Wait {
                        row["route"] = json!(done.route.as_str());
                    }
                    if let Some(note) = done.note {
                        row["note"] = json!(note);
                    }
                }
                Err(refusal) => {
                    failed = true;
                    let refusal = refusal.json();
                    for name in ["ok", "code", "message", "sent"] {
                        row[name] = refusal[name].clone();
                    }
                }
            }
            rows.push(row);
            if failed {
                break;
            }
        }
        let completed = rows.iter().filter(|row| row["ok"] == json!(true)).count();
        let mut result = json!({"ok": !failed, "window_id": args.window_id, "completed": completed, "total": args.steps.len(), "steps": rows});
        // The report must also arrive when the steps used all of their time.
        let closing = Limits { cancelled, deadline: Instant::now() + READ_BUDGET };
        if args.route == RouteChoice::Background && self.front(closing).ok().is_some_and(|now| now != front) {
            result["foreground_changed"] = json!(true);
        }
        if args.after == After::None {
            return Ok(result);
        }
        match self.read(&target, None, false, closing) {
            Ok(reading) => {
                let mut notices = partial_notice(&reading);
                let shown = if args.after == After::Full {
                    outline::render(&reading.lines, limit)
                } else {
                    outline::render_changes(&reading.changes_since(&known), limit)
                };
                notices.extend(shown.notice());
                result["observation"] = json!(self.record(&target, reading.baseline(&known)));
                result["truncated"] = json!(shown.truncated() || !reading.meta["partial"].is_null());
                result[if args.after == After::Full { "text" } else { "changes" }] = json!(shown.text);
                if let Some(notice) = join_notices(notices) {
                    result["notice"] = json!(notice);
                }
                self.show(&target, &reading, &shown.shown);
            }
            // Often the expected result, for example after closing the window.
            Err(refusal) => result["notice"] = json!(format!("The window could not be read afterwards ({}): {}", refusal.code.as_str(), refusal.message)),
        }
        Ok(result)
    }

    fn step(&mut self, target: &Target, step: &Step, before: &mut Reading, route: RouteChoice, limits: Limits) -> Result<Done, Refusal> {
        let event_route = if route == RouteChoice::Foreground { Route::Foreground } else { Route::ProcessEvent };
        match step.action {
            StepAction::Wait => {
                let condition = step.condition()?;
                let own = limits.within(condition.timeout());
                if self.wait(target, &condition, own)? {
                    *before = self.read(target, None, false, limits.within(READ_BUDGET))?;
                    return Ok(Done { route: Route::Accessibility, effect: Effect::Confirmed, note: None });
                }
                let code = if own.deadline < limits.deadline { Code::WaitTimeout } else { Code::TimeBudget };
                Err(Refusal::new(code, format!("{} in time. Nothing was sent by this step.", capital(&condition.describe()))))
            }
            StepAction::Menu => {
                let sent = self.call(target, "menu", json!({"path": step.path}), limits);
                self.after_window(target, sent, before, Route::Accessibility, limits)
            }
            StepAction::Key => self.key(target, step, before, event_route, limits),
            StepAction::Scroll => self.scroll(target, step, before, event_route, limits),
            StepAction::Drag => {
                can_point(before)?;
                for point in step.at.iter().chain(&step.to) {
                    inside(*point, before.size())?;
                }
                let at = step.at.unwrap_or_default();
                let sent = self.call(target, "pointer", json!({"x": at[0], "y": at[1], "to": step.to, "button": step.button, "count": 1}), limits);
                self.after_window(target, sent, before, event_route, limits)
            }
            StepAction::Click => {
                let at = match (step.at, step.element) {
                    (Some(at), _) => {
                        inside(at, before.size())?;
                        at
                    }
                    (None, element) => {
                        let element = self.element(target, element.unwrap_or_default(), limits)?;
                        if element.disabled {
                            return Err(Refusal::new(Code::ElementDisabled, "This element is disabled now. Something else in the window must change first."));
                        }
                        visible_center(&element, before.size())?
                    }
                };
                self.click(target, at, step.button.as_deref().unwrap_or("left"), step.count.unwrap_or(1), before, event_route, limits)
            }
            StepAction::Type if step.element.is_none() => {
                let sent = self.call(target, "type", json!({"parts": crate::advanced::text_events(step.text.as_deref().unwrap_or_default())}), limits);
                self.after_window(target, sent, before, event_route, limits)
            }
            _ => self.on_element(target, step, before, event_route, limits),
        }
    }

    fn on_element(&mut self, target: &Target, step: &Step, before: &mut Reading, event_route: Route, limits: Limits) -> Result<Done, Refusal> {
        let number = step.element.unwrap_or_default();
        let element = self.element(target, number, limits)?;
        if step.action == StepAction::SetValue {
            let seen = self.known(target, number)?;
            if seen.value != element.value {
                self.remember(target, &element);
                return Err(Refusal::new(Code::ElementChanged, format!("The value of element {number} changed since it was shown; it is now {}. Repeat only if it should still be replaced.", shown_value(&element))));
            }
        }
        let mut plan = steps::plan(step, &element)?;
        if plan == Plan::TypeEvents && !element.focused {
            // Many fields accept inserted text only once they are being edited.
            // That is still background work, also in a window without the keys.
            self.call(target, "set", json!({"key": number, "attribute": "AXFocused", "flag": true}), limits)?;
            self.backend.pause(Duration::from_millis(30));
            plan = steps::plan(step, &self.read_element(target, number, limits)?)?;
        }
        let set = |attribute: &str, name: &str, value: Value| ("set", json!({"key": number, "attribute": attribute, name: value}));
        let (op, arguments) = match &plan {
            Plan::Already => return Ok(Done { route: Route::Accessibility, effect: Effect::Confirmed, note: Some("The element was already in this state.".into()) }),
            Plan::Perform(action) => ("perform", json!({"key": number, "action": action})),
            Plan::SetText(text) => set("AXValue", "value", json!(text)),
            Plan::SetNumber(value) => set("AXValue", "value", json!(value)),
            Plan::SetFlag(attribute) => set(attribute, "flag", json!(true)),
            Plan::InsertText(text) => set("AXSelectedText", "value", json!(text)),
            Plan::SelectRange(start, length) => set("AXSelectedTextRange", "range", json!([start, length])),
            Plan::Choose(value) => ("choose", json!({"key": number, "value": value})),
            Plan::TypeEvents => {
                self.call(target, "focused", json!({"key": number}), limits)?;
                ("type", json!({"key": number, "parts": crate::advanced::text_events(step.text.as_deref().unwrap_or_default())}))
            }
            Plan::Click(button) => {
                let at = visible_center(&element, before.size())?;
                return self.click(target, at, button, 1, before, event_route, limits);
            }
        };
        let route = if plan == Plan::TypeEvents { event_route } else { Route::Accessibility };
        let sent = self.call(target, op, arguments, limits)?;
        if sent["status"] != json!("no_reply") {
            // Applications apply a change a moment after accepting it.
            for attempt in 0..4 {
                self.backend.pause(Duration::from_millis(if attempt == 0 { 30 } else { 80 }));
                let Ok(after) = self.read_element(target, number, limits.within(READ_BUDGET)) else { break };
                let seen = steps::effect(step, &plan, &element, &after);
                if seen.is_none() && plan != Plan::TypeEvents {
                    break;
                }
                if matches!(seen, Some(Effect::Confirmed | Effect::Changed)) || (seen.is_some() && attempt == 3) {
                    self.remember(target, &after);
                    return Ok(Done { route, effect: seen.unwrap_or(Effect::NoneSeen), note: None });
                }
            }
        }
        let done = self.after_window(target, Ok(sent), before, route, limits);
        if let Ok(after) = self.read_element(target, number, limits.within(READ_BUDGET)) {
            self.remember(target, &after);
        }
        done
    }

    fn key(&mut self, target: &Target, step: &Step, before: &mut Reading, event_route: Route, limits: Limits) -> Result<Done, Refusal> {
        let refused = |error: String| Refusal::new(Code::InvalidKey, format!("{error}. Nothing was sent."));
        let chord = crate::chord::parse(step.key.as_deref().unwrap_or_default()).map_err(refused)?;
        let mut arguments = crate::advanced::key_event(&crate::chord::resolve(&chord, &self.backend.layout()).map_err(refused)?);
        if let Some(number) = step.element {
            let element = self.element(target, number, limits)?;
            if element.secure {
                return Err(Refusal::new(Code::SecureField, "Direct keyboard input to a password field is disabled. Focus a different element."));
            }
            // Return in a field is an action many applications publish.
            let confirm = chord.key == crate::chord::Key::Code(crate::chord::RETURN) && !chord.modifiers.any() && element.actions.iter().any(|name| name == "AXConfirm");
            if confirm {
                let sent = self.call(target, "perform", json!({"key": number, "action": "AXConfirm"}), limits);
                return self.after_window(target, sent, before, Route::Accessibility, limits);
            }
            self.focus(target, &element, limits)?;
            arguments["key"] = json!(number);
        }
        let sent = self.call(target, "key", arguments, limits)?;
        let route = if sent["menu"] == json!(true) { Route::Accessibility } else { event_route };
        self.after_window(target, Ok(sent), before, route, limits)
    }

    fn scroll(&mut self, target: &Target, step: &Step, before: &mut Reading, event_route: Route, limits: Limits) -> Result<Done, Refusal> {
        let direction = crate::input::ScrollDirection::parse(step.direction.as_deref().unwrap_or_default()).map_err(|error| Refusal::new(Code::InvalidArguments, error.to_string()))?;
        let (dx, dy) = direction.delta(step.pixels.unwrap_or(crate::input::DEFAULT_SCROLL_PIXELS) as i32);
        if let Some(number) = step.element {
            self.element(target, number, limits)?;
        }
        let info = self.call(target, "scroll_info", json!({"key": step.element, "horizontal": dx != 0}), limits)?;
        let number = |name: &str| info[name].as_f64().unwrap_or(f64::NAN);
        let position = truth(&info["settable"]).then(|| steps::scroll_position(number("value"), (dx + dy) as f64, number("content"), number("viewport"))).flatten();
        if let Some(position) = position {
            if (position - number("value")).abs() < 1e-6 {
                return Ok(Done { route: Route::Accessibility, effect: Effect::NoneSeen, note: Some("This area is already at that end.".into()) });
            }
            let sent = self.call(target, "set", json!({"key": info["bar"], "attribute": "AXValue", "value": position}), limits);
            return self.after_window(target, sent, before, Route::Accessibility, limits);
        }
        let center = info["center"].as_array().filter(|center| center.len() == 2).ok_or_else(|| Refusal::new(Code::WindowNotReadable, "The area to scroll has no readable position."))?;
        let sent = self.call(target, "wheel", json!({"x": center[0], "y": center[1], "dx": dx, "dy": dy}), limits);
        self.after_window(target, sent, before, event_route, limits)
    }

    #[allow(clippy::too_many_arguments)]
    fn click(&mut self, target: &Target, at: [f64; 2], button: &str, count: u8, before: &mut Reading, route: Route, limits: Limits) -> Result<Done, Refusal> {
        can_point(before)?;
        let sent = self.call(target, "pointer", json!({"x": at[0], "y": at[1], "button": button, "count": count}), limits);
        self.after_window(target, sent, before, route, limits)
    }

    fn focus(&mut self, target: &Target, element: &ElementState, limits: Limits) -> Result<(), Refusal> {
        if !element.focused && element.settable.iter().any(|name| name == "AXFocused") {
            self.call(target, "set", json!({"key": element.key, "attribute": "AXFocused", "flag": true}), limits)?;
            self.backend.pause(Duration::from_millis(30));
        }
        self.call(target, "focused", json!({"key": element.key}), limits).map(|_| ())
    }

    /// Compare the whole window after an operation whose element cannot tell.
    fn after_window(&mut self, target: &Target, sent: Result<Value, Refusal>, before: &mut Reading, route: Route, limits: Limits) -> Result<Done, Refusal> {
        let unanswered = sent?["status"] == json!("no_reply");
        let until = Instant::now() + SETTLE_BUDGET;
        let mut latest: Option<Vec<Line>> = None;
        let mut changed = false;
        let mut readable = false;
        loop {
            self.backend.pause(POLL);
            // The action was sent: from here on time limits only end the looking.
            let own = Limits { cancelled: limits.cancelled, deadline: Instant::now() + READ_BUDGET };
            match self.read(target, None, false, own) {
                Ok(reading) => {
                    readable = true;
                    let now_changed = !reading.changes_since(&before.lines).is_empty();
                    let settled = latest.as_ref().is_some_and(|lines| reading.changes_since(lines).is_empty());
                    latest = Some(reading.lines.clone());
                    changed |= now_changed;
                    if (now_changed && settled) || Instant::now() >= until {
                        *before = reading;
                        break;
                    }
                }
                Err(refusal) if refusal.code == Code::WindowNotFound => {
                    return Ok(Done { route, effect: Effect::Changed, note: Some("The window is gone after this step.".into()) });
                }
                Err(refusal) if refusal.code == Code::Cancelled => {
                    return Err(Refusal::unknown("The request was cancelled after this step was sent. Observe the window before repeating it."));
                }
                Err(_) if Instant::now() >= until => break,
                Err(_) => {}
            }
        }
        match (changed, unanswered) {
            (true, _) => Ok(Done { route, effect: Effect::Changed, note: unanswered.then(|| "The application changed but did not confirm the action; it may be showing a dialog.".into()) }),
            (false, true) => Err(Refusal::unknown("The application did not answer and nothing visible changed. The action may still happen: observe the window before repeating it.")),
            (false, false) if !readable => Ok(Done { route, effect: Effect::Unverified, note: Some("The window could not be read after this step.".into()) }),
            (false, false) => Ok(Done { route, effect: Effect::NoneSeen, note: (route != Route::Accessibility).then(|| "Nothing visible changed. This window may ignore background input; if the step was needed, look at the window before trying route foreground.".into()) }),
        }
    }

    fn wait(&mut self, target: &Target, condition: &Condition, limits: Limits) -> Result<bool, Refusal> {
        loop {
            let reading = match self.read(target, None, false, Limits { cancelled: limits.cancelled, deadline: Instant::now() + READ_BUDGET }) {
                Ok(reading) => reading,
                Err(refusal) if refusal.code == Code::AppNotResponding && Instant::now() < limits.deadline => {
                    self.backend.pause(POLL);
                    continue;
                }
                Err(refusal) => return Err(refusal),
            };
            // A partial reading cannot prove that something is gone.
            if condition.met(&reading.lines) && (reading.complete() || !condition.gone.unwrap_or(false)) {
                return Ok(true);
            }
            if Instant::now() + POLL >= limits.deadline {
                return Ok(false);
            }
            self.backend.pause(POLL);
        }
    }

    fn call(&mut self, target: &Target, op: &str, arguments: Value, limits: Limits) -> Result<Value, Refusal> {
        limits.check()?;
        let mut request = target.request(op);
        if let (Some(request), Some(arguments)) = (request.as_object_mut(), arguments.as_object()) {
            request.extend(arguments.clone());
        }
        if let Some(session) = self.sessions.get(&target.key()) {
            request["epoch"] = json!(session.epoch);
        }
        self.backend.call(request, limits)
    }

    fn front(&mut self, limits: Limits) -> Result<Value, Refusal> {
        Ok(self.backend.call(json!({"op": "front"}), limits)?["pid"].clone())
    }

    fn read(&mut self, target: &Target, element: Option<u32>, everything: bool, limits: Limits) -> Result<Reading, Refusal> {
        limits.check()?;
        let mut request = target.request("tree");
        request["include_offscreen"] = json!(everything);
        request["max_nodes"] = json!(MAX_NODES);
        request["text_limit"] = json!(TEXT_LIMIT);
        if element.is_some() {
            request["key"] = json!(element);
            if let Some(session) = self.sessions.get(&target.key()) {
                request["epoch"] = json!(session.epoch);
            }
        }
        let mut meta = self.backend.call(request, limits)?;
        let nodes: Vec<Node> = serde_json::from_value(meta["nodes"].take()).map_err(|_| Refusal::new(Code::WindowNotReadable, "The window returned elements that cannot be read."))?;
        let epoch = meta["epoch"].as_u64().unwrap_or(0);
        self.counter += 1;
        if self.sessions.len() >= MAX_SESSIONS && !self.sessions.contains_key(&target.key()) {
            if let Some(oldest) = self.sessions.iter().min_by_key(|(_, session)| session.used).map(|(key, _)| key.clone()) {
                self.sessions.remove(&oldest);
            }
        }
        let session = self.sessions.entry(target.key()).or_default();
        session.used = self.counter;
        if session.epoch != epoch {
            // The native side started new numbers: old ones mean nothing now.
            *session = Session { epoch, used: self.counter, ..Default::default() };
        }
        let lines = outline::lines(&nodes, everything || element.is_some());
        Ok(Reading { meta, nodes, lines })
    }

    fn known(&self, target: &Target, element: u32) -> Result<&Seen, Refusal> {
        self.sessions.get(&target.key()).and_then(|session| session.seen.get(&element)).ok_or_else(|| {
            Refusal::new(Code::ElementNotFound, format!("Element {element} was not shown for this window. Use a number from computer_observe."))
        })
    }

    fn read_element(&mut self, target: &Target, number: u32, limits: Limits) -> Result<ElementState, Refusal> {
        let value = self.call(target, "element", json!({"key": number, "text_limit": TEXT_LIMIT}), limits)?;
        serde_json::from_value(value).map_err(|_| Refusal::new(Code::WindowNotReadable, "The element returned a state that cannot be read."))
    }

    /// Read an element again and make sure it is still what the caller saw.
    fn element(&mut self, target: &Target, number: u32, limits: Limits) -> Result<ElementState, Refusal> {
        let seen = self.known(target, number)?.clone();
        let element = self.read_element(target, number, limits)?;
        if seen.role != element.role || seen.label != element.label {
            self.remember(target, &element);
            return Err(Refusal::new(Code::ElementChanged, format!("Element {number} is different now: it reads '{}'. Check that it is still the right one, then repeat the step.", outline::cut(&outline::clean(&element.label), 80))));
        }
        Ok(element)
    }

    fn remember(&mut self, target: &Target, element: &ElementState) {
        if let Some(session) = self.sessions.get_mut(&target.key()) {
            session.seen.insert(element.key, Seen { role: element.role.clone(), label: element.label.clone(), value: element.value.clone() });
        }
    }

    fn show(&mut self, target: &Target, reading: &Reading, shown: &[u32]) {
        let Some(session) = self.sessions.get_mut(&target.key()) else { return };
        let shown: std::collections::HashSet<u32> = shown.iter().copied().collect();
        for node in reading.nodes.iter().filter(|node| shown.contains(&node.key)) {
            session.seen.insert(node.key, Seen { role: node.role.clone(), label: node.label.clone(), value: node.value.clone() });
        }
    }

    fn record(&mut self, target: &Target, lines: Vec<Line>) -> String {
        self.counter += 1;
        let id = self.counter;
        if let Some(session) = self.sessions.get_mut(&target.key()) {
            session.observations.push_back((id, lines));
            while session.observations.len() > KEPT_OBSERVATIONS {
                session.observations.pop_front();
            }
        }
        format!("o{id}")
    }

    fn observation(&self, target: &Target, id: &str) -> Option<Vec<Line>> {
        let id: u64 = id.strip_prefix('o')?.parse().ok()?;
        self.sessions.get(&target.key())?.observations.iter().find(|(known, _)| *known == id).map(|(_, lines)| lines.clone())
    }
}

impl<'a> Limits<'a> {
    /// The same request with a shorter time limit for one part of it.
    fn within(self, duration: Duration) -> Limits<'a> {
        Limits { cancelled: self.cancelled, deadline: self.deadline.min(Instant::now() + duration) }
    }
}

/// The native side may write a condition as a number.
fn truth(value: &Value) -> bool {
    value.as_bool().unwrap_or_else(|| value.as_f64().is_some_and(|number| number != 0.0))
}

fn capital(text: &str) -> String {
    let mut characters = text.chars();
    characters.next().map_or(String::new(), |first| first.to_uppercase().collect::<String>() + characters.as_str())
}

fn shown_value(element: &ElementState) -> String {
    match &element.value {
        Some(NodeValue::Text(text)) if text.is_empty() => "empty".into(),
        Some(NodeValue::Text(text)) => format!("'{}'", outline::cut(&outline::clean(text), 80)),
        Some(NodeValue::Number(number)) => number.to_string(),
        None => "empty".into(),
    }
}

fn inside(point: [f64; 2], window: (f64, f64)) -> Result<(), Refusal> {
    if point[0] < window.0 && point[1] < window.1 {
        return Ok(());
    }
    Err(Refusal::new(Code::InvalidArguments, format!("The point is outside the window, which is {:.0} by {:.0} points. Nothing was sent.", window.0, window.1)))
}

fn can_point(window: &Reading) -> Result<(), Refusal> {
    if window.flag("minimized") {
        return Err(Refusal::new(Code::WindowNotVisible, "This window is minimized, so a pointer event cannot reach it. Use press or another action on the element. Nothing was sent."));
    }
    Ok(())
}

fn visible_center(element: &ElementState, window: (f64, f64)) -> Result<[f64; 2], Refusal> {
    element.center(window).ok_or_else(|| Refusal::new(Code::ElementNotVisible, "This element is not in view. Use reveal or scroll first. Nothing was sent."))
}

fn describe(target: &Target, reading: &Reading) -> Value {
    let mut state = Vec::new();
    for (name, label) in [("frontmost", "front application"), ("minimized", "minimized"), ("reduced", "shown reduced")] {
        if reading.flag(name) {
            state.push(label);
        }
    }
    if !reading.flag("on_screen") {
        state.push("not on screen");
    }
    json!({"ok": true, "window_id": target.window_id, "pid": reading.meta["pid"], "app": reading.meta["app"], "title": outline::cut(&outline::clean(reading.meta["title"].as_str().unwrap_or("")), 120),
        "size": [reading.number("width").round(), reading.number("height").round()], "state": state})
}

fn partial_notice(reading: &Reading) -> Vec<String> {
    let mut notices = Vec::new();
    match reading.meta["partial"].as_str() {
        Some("size") => notices.push("This window has more elements than can be read at once; the rest is missing here.".into()),
        Some("time") => notices.push("Reading stopped at the time limit; the rest of the window is missing here.".into()),
        Some(_) => notices.push("The application stopped answering; the rest of the window is missing here.".into()),
        None => {}
    }
    if let Some(count) = reading.meta["unreadable"].as_u64().filter(|count| *count > 0) {
        notices.push(format!("{count} elements could not be read."));
    }
    if reading.lines.is_empty() && notices.is_empty() {
        notices.push("This window publishes no readable elements. Use image to see it.".into());
    }
    notices
}

/// Observe and attach the picture the caller asked for. A picture that cannot
/// be taken never hides the text.
pub fn observe_with_image(control: &mut WindowControl, args: &ObserveArgs, scope: &str, cancelled: &AtomicBool) -> Result<(Value, Option<crate::capture::WindowPicture>), Refusal> {
    let mut result = control.observe(args, scope, cancelled)?;
    let picture = match args.window_id.filter(|_| args.image) {
        None => None,
        Some(window_id) => match crate::capture::window_picture(window_id, args.pid) {
            Ok(picture) => {
                result["image_size"] = json!([picture.width, picture.height]);
                // Multiply a pixel of the picture by this to get a point for `at`.
                result["points_per_pixel"] = json!(round3(result["size"][0].as_f64().unwrap_or(0.0) / picture.width.max(1) as f64));
                Some(picture)
            }
            Err(error) => {
                result["image_error"] = json!(format!("{error:#}"));
                None
            }
        },
    };
    Ok((result, picture))
}

fn round3(value: f64) -> f64 {
    (value * 1000.0).round() / 1000.0
}

#[cfg(test)]
#[path = "window_control_tests.rs"]
mod tests;
