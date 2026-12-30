//! A simulated application drives the whole policy without a desktop.
use super::*;
use std::cell::RefCell;
use std::rc::Rc;

type React = Box<dyn FnMut(&mut App, &Value) -> Result<Value, Refusal>>;
type Tick = Box<dyn FnMut(&mut App, usize)>;

#[derive(Default)]
struct App {
    epoch: u64,
    nodes: Vec<Value>,
    /// Extra facts for the single-element read.
    details: HashMap<u32, Value>,
    calls: Vec<Value>,
    front: i64,
    partial: Option<&'static str>,
    minimized: bool,
    /// Runs when an operation other than a read arrives.
    react: Option<React>,
    /// Runs before each reading, with the number of the reading.
    tick: Option<Tick>,
    reads: usize,
    list_pid: Option<u64>,
    scroll: Value,
}

struct Fake(Rc<RefCell<App>>);

impl Backend for Fake {
    fn call(&mut self, request: Value, limits: Limits) -> Result<Value, Refusal> {
        limits.check()?;
        let mut app = self.0.borrow_mut();
        let op = request["op"].as_str().unwrap().to_string();
        match op.as_str() {
            "front" => return Ok(json!({"pid": app.front})),
            "list" => {
                app.list_pid = request["pid"].as_u64();
                return Ok(json!({"windows": [
                    {"window_id": 7, "pid": 70, "app": "Mail", "title": "Inbox", "width": 800.0, "height": 600.0, "on_screen": true, "front": false},
                    {"window_id": 8, "pid": 80, "app": "Notes", "title": "Ideas", "width": 400.0, "height": 300.0, "on_screen": true, "front": 1}
                ], "truncated": false, "titles_available": true}));
            }
            "tree" => {
                if request["key"].is_number() && request["epoch"] != json!(app.epoch) {
                    return Err(Refusal::new(Code::ObservationExpired, "window changed"));
                }
                app.reads += 1;
                let reads = app.reads;
                if let Some(mut tick) = app.tick.take() {
                    tick(&mut app, reads);
                    app.tick = Some(tick);
                }
                if app.nodes.is_empty() {
                    return Err(Refusal::new(Code::WindowNotFound, "gone"));
                }
                let nodes = match request.get("key").and_then(Value::as_u64) {
                    Some(key) => app.nodes.iter().filter(|node| node["key"] == json!(key)).map(|node| { let mut node = node.clone(); node.as_object_mut().unwrap().remove("parent"); node }).collect(),
                    None => app.nodes.clone(),
                };
                return Ok(json!({"epoch": app.epoch, "pid": 70, "app": "Mail", "title": "Inbox", "width": 800.0, "height": 600.0, "minimized": app.minimized, "on_screen": true, "frontmost": 1, "reduced": 0, "nodes": nodes, "partial": app.partial, "unreadable": 0}));
            }
            "element" => {
                assert_eq!(request["epoch"], json!(app.epoch), "stale epoch must not be used");
                let key = request["key"].as_u64().unwrap() as u32;
                let mut node = app.nodes.iter().find(|node| node["key"] == json!(key)).cloned().ok_or_else(|| Refusal::new(Code::ElementGone, "gone"))?;
                if let Some(details) = app.details.get(&key) {
                    node.as_object_mut().unwrap().extend(details.as_object().unwrap().clone());
                }
                return Ok(node);
            }
            "scroll_info" => return Ok(app.scroll.clone()),
            _ => {}
        }
        app.calls.push(request.clone());
        match app.react.take() {
            Some(mut react) => {
                let result = react(&mut app, &request);
                app.react = Some(react);
                result
            }
            None => Ok(json!({"status": "accepted"})),
        }
    }
    fn layout(&mut self) -> Vec<crate::chord::LayoutKey> {
        Vec::new()
    }
    fn pause(&mut self, _: Duration) {}
}

fn node(key: u32, role: &str, label: &str) -> Value {
    json!({"key": key, "parent": 0, "role": role, "label": label})
}
fn mail() -> Vec<Value> {
    vec![
        json!({"key": 1, "role": "AXWindow", "label": "Inbox"}),
        json!({"key": 2, "parent": 0, "role": "AXTextField", "label": "To", "value": {"text": ""}}),
        node(3, "AXButton", "Send"),
        json!({"key": 4, "parent": 0, "role": "AXStaticText", "value": {"text": "Draft"}}),
    ]
}
fn setup(nodes: Vec<Value>) -> (WindowControl<Fake>, Rc<RefCell<App>>) {
    let app = Rc::new(RefCell::new(App { epoch: 1, nodes, front: 80, scroll: json!({"center": [10.0, 10.0]}), ..Default::default() }));
    app.borrow_mut().details.insert(2, json!({"settable": ["AXValue", "AXSelectedText", "AXFocused"], "actions": ["AXConfirm"], "frame": [10, 10, 100, 20]}));
    app.borrow_mut().details.insert(3, json!({"actions": ["AXPress"], "frame": [10, 40, 60, 20]}));
    (WindowControl::new(Fake(app.clone())), app)
}
fn observe(control: &mut WindowControl<Fake>, value: Value) -> Result<Value, Refusal> {
    control.observe(&serde_json::from_value(value).unwrap(), "s", &AtomicBool::new(false))
}
fn act(control: &mut WindowControl<Fake>, value: Value) -> Result<Value, Refusal> {
    control.act(&serde_json::from_value(value).unwrap(), "s", &AtomicBool::new(false))
}
fn set_text(app: &mut App, key: u32, text: &str) {
    let node = app.nodes.iter_mut().find(|node| node["key"] == json!(key)).unwrap();
    node["value"] = json!({"text": text});
}

#[test]
fn an_observation_is_compact_and_a_second_one_only_lists_changes() {
    let (mut control, app) = setup(mail());
    let first = observe(&mut control, json!({"window_id": 7})).unwrap();
    assert_eq!(first["text"], "2 field To = (empty)\n3 button Send\n| Draft");
    assert_eq!((first["ok"].as_bool(), first["truncated"].as_bool()), (Some(true), Some(false)));
    assert_eq!(first["state"], json!(["front application"]));
    set_text(&mut app.borrow_mut(), 4, "Sent");
    let second = observe(&mut control, json!({"window_id": 7, "since": first["observation"]})).unwrap();
    assert_eq!(second["changes"], "~ | Sent (was | Draft)");
    assert!(second.get("text").is_none());
    let third = observe(&mut control, json!({"window_id": 7, "since": second["observation"]})).unwrap();
    assert_eq!(third["changes"], "");
    let lost = observe(&mut control, json!({"window_id": 7, "since": "o9999"})).unwrap();
    assert!(lost["text"].is_string() && lost["notice"].as_str().unwrap().contains("no longer kept"));
}

#[test]
fn windows_are_listed_and_filtered_without_a_window_id() {
    let (mut control, app) = setup(mail());
    let by_process = observe(&mut control, json!({"pid": 80})).unwrap();
    assert_eq!(app.borrow().list_pid, Some(80));
    assert_eq!(by_process["windows"].as_array().unwrap().len(), 1);
    assert_eq!(by_process["windows"][0]["pid"], 80);
    assert_eq!(observe(&mut control, json!({})).unwrap()["windows"].as_array().unwrap().len(), 2);
    let found = observe(&mut control, json!({"query": "notes"})).unwrap();
    assert_eq!((&found["windows"][0]["window_id"], &found["windows"][0]["front"], &found["windows"][0]["on_screen"]), (&json!(8), &json!(true), &json!(true)));
    assert_eq!(observe(&mut control, json!({"image": true})).unwrap_err().code, Code::InvalidArguments);
}

#[test]
fn a_partial_reading_is_returned_with_a_notice() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().partial = Some("time");
    let result = observe(&mut control, json!({"window_id": 7})).unwrap();
    assert!(result["text"].as_str().unwrap().contains("button Send"));
    assert!(result["truncated"] == json!(true) && result["notice"].as_str().unwrap().contains("time limit"));
}

#[test]
fn what_a_partial_reading_missed_is_never_reported_as_gone() {
    let (mut control, app) = setup(mail());
    let first = observe(&mut control, json!({"window_id": 7})).unwrap();
    let unread = app.borrow_mut().nodes.remove(2);
    app.borrow_mut().partial = Some("unresponsive");
    set_text(&mut app.borrow_mut(), 4, "Sent");
    let second = observe(&mut control, json!({"window_id": 7, "since": first["observation"]})).unwrap();
    assert_eq!(second["changes"], "~ | Sent (was | Draft)");
    // Read again: nothing new. Really gone: reported.
    app.borrow_mut().partial = None;
    app.borrow_mut().nodes.insert(2, unread);
    let third = observe(&mut control, json!({"window_id": 7, "since": second["observation"]})).unwrap();
    assert_eq!(third["changes"], "");
    app.borrow_mut().nodes.remove(2);
    let fourth = observe(&mut control, json!({"window_id": 7, "since": third["observation"]})).unwrap();
    assert_eq!(fourth["changes"], "- 3 button Send");
}

#[test]
fn search_and_single_elements_stay_small_and_give_the_full_text() {
    let (mut control, app) = setup(mail());
    let long = "word ".repeat(100);
    set_text(&mut app.borrow_mut(), 2, &long);
    let found = observe(&mut control, json!({"window_id": 7, "query": "send"})).unwrap();
    assert_eq!((found["text"].as_str(), found["matches"].as_u64()), (Some("3 button Send"), Some(1)));
    assert_eq!(observe(&mut control, json!({"window_id": 7, "element": 2})).unwrap_err().code, Code::ElementNotFound);
    observe(&mut control, json!({"window_id": 7})).unwrap();
    assert_eq!(observe(&mut control, json!({"window_id": 7, "element": 2})).unwrap()["value"], long);
    assert!(observe(&mut control, json!({"window_id": 7, "query": "zzz"})).unwrap()["notice"].as_str().unwrap().contains("Nothing in this window"));
}

#[test]
fn several_steps_run_in_one_call_and_report_route_effect_and_changes() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().react = Some(Box::new(|app, request| {
        match request["op"].as_str().unwrap() {
            "set" => { let text = request["value"].as_str().unwrap().to_string(); set_text(app, 2, &text); }
            "perform" => set_text(app, 4, "Sent"),
            other => panic!("unexpected {other}"),
        }
        Ok(json!({"status": "accepted"}))
    }));
    observe(&mut control, json!({"window_id": 7})).unwrap();
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "set_value", "element": 2, "value": "ann"}, {"action": "press", "element": 3}]})).unwrap();
    assert_eq!((result["ok"].as_bool(), result["completed"].as_u64(), result["total"].as_u64()), (Some(true), Some(2), Some(2)));
    assert_eq!(result["steps"][0], json!({"step": 1, "action": "set_value", "ok": true, "route": "accessibility", "effect": "confirmed"}));
    assert_eq!(result["steps"][1]["effect"], "changed");
    assert_eq!(result["changes"], "~ 2 field To = ann (was empty)\n~ | Sent (was | Draft)");
    assert!(result.get("foreground_changed").is_none());
    // The value written by the first call is known, so it can be replaced.
    assert_eq!(act(&mut control, json!({"window_id": 7, "steps": [{"action": "set_value", "element": 2, "value": "bob"}]})).unwrap()["ok"], true);
}

#[test]
fn the_first_failure_stops_the_rest() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().nodes[2]["disabled"] = json!(true);
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "press", "element": 3}, {"action": "set_value", "element": 2, "value": "x"}]})).unwrap();
    assert_eq!((result["ok"].as_bool(), result["completed"].as_u64(), result["steps"].as_array().unwrap().len()), (Some(false), Some(0), 1));
    assert_eq!((result["steps"][0]["code"].as_str(), result["steps"][0]["sent"].as_str()), (Some("element_disabled"), Some("no")));
    assert!(app.borrow().calls.is_empty(), "nothing may be sent");
}

#[test]
fn every_step_is_checked_before_the_first_one_runs() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    for (bad, code) in [(json!({"action": "key", "key": "nope"}), Code::InvalidKey), (json!({"action": "press", "element": 99}), Code::ElementNotFound), (json!({"action": "press"}), Code::InvalidArguments)] {
        let refusal = act(&mut control, json!({"window_id": 7, "steps": [{"action": "press", "element": 3}, bad]})).unwrap_err();
        assert_eq!(refusal.code, code);
        assert!(refusal.message.starts_with("Step 2: ") && refusal.message.ends_with("No step was run."));
    }
    assert!(app.borrow().calls.is_empty());
}

#[test]
fn a_number_is_refused_when_the_element_became_something_else() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().nodes[2]["label"] = json!("Delete all");
    let press = json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]});
    let result = act(&mut control, press.clone()).unwrap();
    assert_eq!(result["steps"][0]["code"], "element_changed");
    assert!(result["steps"][0]["message"].as_str().unwrap().contains("Delete all") && app.borrow().calls.is_empty());
    // The caller has now seen the new name and may decide to go on.
    assert_eq!(act(&mut control, press).unwrap()["ok"], true);
}

#[test]
fn a_value_edited_by_someone_else_is_not_overwritten_unseen() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    set_text(&mut app.borrow_mut(), 2, "typed by the person");
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "set_value", "element": 2, "value": "x"}]})).unwrap();
    assert_eq!(result["steps"][0]["code"], "element_changed");
    assert!(result["steps"][0]["message"].as_str().unwrap().contains("typed by the person") && app.borrow().calls.is_empty());
}

#[test]
fn an_action_without_an_answer_is_unknown_unless_the_window_changed() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|_, _| Ok(json!({"status": "no_reply"}))));
    let press = json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]});
    let result = act(&mut control, press.clone()).unwrap();
    assert_eq!((result["steps"][0]["code"].as_str(), result["steps"][0]["sent"].as_str()), (Some("outcome_unknown"), Some("unknown")));
    assert_eq!(app.borrow().calls.len(), 1, "an uncertain action is never repeated");
    app.borrow_mut().react = Some(Box::new(|app, _| { app.nodes.push(node(9, "AXButton", "Discard")); Ok(json!({"status": "no_reply"})) }));
    let result = act(&mut control, press).unwrap();
    assert_eq!((result["steps"][0]["ok"].as_bool(), result["steps"][0]["effect"].as_str()), (Some(true), Some("changed")));
    assert!(result["changes"].as_str().unwrap().contains("+ 9 button Discard"));
}

#[test]
fn background_events_without_a_visible_effect_are_reported_as_such() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|_, _| Ok(json!({"status": "posted"}))));
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "click", "at": [20, 30]}]})).unwrap();
    let step = &result["steps"][0];
    assert_eq!((step["route"].as_str(), step["effect"].as_str()), (Some("process_event"), Some("none_seen")));
    assert!(step["note"].as_str().unwrap().contains("may ignore background input"));
    assert_eq!(act(&mut control, json!({"window_id": 7, "steps": [{"action": "click", "at": [900, 30]}]})).unwrap()["steps"][0]["code"], "invalid_arguments");
}

#[test]
fn a_minimized_window_takes_element_actions_but_no_pointer() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().minimized = true;
    observe(&mut control, json!({"window_id": 7})).unwrap();
    for step in [json!({"action": "click", "element": 3}), json!({"action": "drag", "at": [1, 1], "to": [9, 9]})] {
        assert_eq!(act(&mut control, json!({"window_id": 7, "steps": [step]})).unwrap()["steps"][0]["code"], "window_not_visible");
    }
    assert!(app.borrow().calls.is_empty());
    assert_eq!(act(&mut control, json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]})).unwrap()["ok"], true);
}

#[test]
fn the_window_comes_to_the_front_only_when_asked() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|_, request| if request["op"] == "key" { Err(Refusal::new(Code::NeedsForeground, "Repeat with route foreground.")) } else { Ok(json!({"status": "accepted"})) }));
    let steps = json!([{"action": "key", "key": "cmd+s"}]);
    let refused = act(&mut control, json!({"window_id": 7, "steps": steps})).unwrap();
    assert_eq!(refused["steps"][0]["code"], "needs_foreground");
    assert!(app.borrow().calls.iter().all(|call| call["op"] != "activate"), "never as a silent fallback");
    app.borrow_mut().calls.clear();
    act(&mut control, json!({"window_id": 7, "steps": steps, "route": "foreground"})).unwrap();
    assert_eq!(app.borrow().calls[0]["op"], "activate");
}

#[test]
fn a_front_application_that_changed_meanwhile_is_reported() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|app, _| { app.front = 70; Ok(json!({"status": "accepted"})) }));
    assert_eq!(act(&mut control, json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]})).unwrap()["foreground_changed"], true);
}

#[test]
fn password_keys_never_take_the_shortcut_or_confirm_route() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().details.get_mut(&2).unwrap()["secure"] = json!(true);
    observe(&mut control, json!({"window_id": 7})).unwrap();
    for key in ["return", "cmd+v", "backspace"] {
        let reply = act(&mut control, json!({"window_id": 7, "steps": [{"action": "key", "key": key, "element": 2}]})).unwrap();
        assert_eq!(reply["steps"][0]["code"], "secure_field");
    }
    assert!(app.borrow().calls.is_empty());
}

#[test]
fn return_uses_the_published_confirm_action_and_other_keys_need_the_focus() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    act(&mut control, json!({"window_id": 7, "steps": [{"action": "key", "key": "return", "element": 2}]})).unwrap();
    assert_eq!((app.borrow().calls[0]["op"].clone(), app.borrow().calls[0]["action"].clone()), (json!("perform"), json!("AXConfirm")));
    app.borrow_mut().calls.clear();
    act(&mut control, json!({"window_id": 7, "steps": [{"action": "key", "key": "tab", "element": 2}]})).unwrap();
    let ops: Vec<Value> = app.borrow().calls.iter().map(|call| call["op"].clone()).collect();
    assert_eq!(ops, [json!("set"), json!("focused"), json!("key")]);
    assert_eq!(app.borrow().calls[2]["code"], 48);
}

#[test]
fn a_field_that_accepts_text_only_while_edited_is_focused_first() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().details.insert(2, json!({"settable": ["AXFocused"]}));
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|app, request| {
        if request["attribute"] == "AXFocused" {
            app.details.insert(2, json!({"settable": ["AXFocused", "AXSelectedText"], "focused": true}));
        } else {
            assert_eq!(request["attribute"], "AXSelectedText");
            set_text(app, 2, "hi");
        }
        Ok(json!({"status": "accepted"}))
    }));
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "type", "element": 2, "text": "hi"}]})).unwrap();
    assert_eq!((result["steps"][0]["route"].as_str(), result["steps"][0]["effect"].as_str()), (Some("accessibility"), Some("confirmed")));
}

#[test]
fn scrolling_uses_the_scroll_bar_or_a_wheel_event_of_the_same_distance() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().scroll = json!({"center": [10.0, 10.0], "bar": 50, "value": 0.0, "settable": true, "content": 1200.0, "viewport": 200.0});
    act(&mut control, json!({"window_id": 7, "steps": [{"action": "scroll", "direction": "down", "pixels": 250}]})).unwrap();
    assert_eq!((app.borrow().calls[0]["op"].clone(), app.borrow().calls[0]["value"].clone()), (json!("set"), json!(0.25)));
    let end = act(&mut control, json!({"window_id": 7, "steps": [{"action": "scroll", "direction": "up"}]})).unwrap();
    assert!(end["steps"][0]["note"].as_str().unwrap().contains("already at that end"));
    app.borrow_mut().calls.clear();
    app.borrow_mut().scroll = json!({"center": [10.0, 10.0]});
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "scroll", "direction": "up", "pixels": 250}]})).unwrap();
    assert_eq!((app.borrow().calls[0]["op"].clone(), app.borrow().calls[0]["dy"].clone()), (json!("wheel"), json!(-250)));
    assert_eq!(result["steps"][0]["route"], "process_event");
}

#[test]
fn waiting_ends_when_the_text_appears_and_says_so_when_it_does_not() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    let start = app.borrow().reads;
    app.borrow_mut().tick = Some(Box::new(move |app, reads| if reads == start + 5 { set_text(app, 4, "Saved") }));
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "wait", "text": "saved"}]})).unwrap();
    assert_eq!((result["steps"][0]["ok"].as_bool(), result["steps"][0]["effect"].as_str()), (Some(true), Some("confirmed")));
    let missed = act(&mut control, json!({"window_id": 7, "steps": [{"action": "wait", "text": "printed", "timeout_ms": 200}, {"action": "press", "element": 3}]})).unwrap();
    assert_eq!((missed["steps"][0]["code"].as_str(), missed["completed"].as_u64()), (Some("wait_timeout"), Some(0)));
    let observed = observe(&mut control, json!({"window_id": 7, "wait": {"text": "printed", "timeout_ms": 200}})).unwrap();
    assert_eq!((observed["ok"].as_bool(), observed["code"].as_str()), (Some(false), Some("wait_timeout")));
    assert!(observed["text"].as_str().unwrap().contains("Saved"), "the current state is still returned");
}

#[test]
fn a_partial_reading_never_proves_that_something_is_gone() {
    let (mut control, app) = setup(mail());
    app.borrow_mut().partial = Some("time");
    let result = observe(&mut control, json!({"window_id": 7, "wait": {"text": "printed", "gone": true, "timeout_ms": 200}})).unwrap();
    assert_eq!(result["code"], "wait_timeout");
}

#[test]
fn closing_the_window_is_a_result_and_not_an_error() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    app.borrow_mut().react = Some(Box::new(|app, _| { app.nodes.clear(); Ok(json!({"status": "accepted"})) }));
    let result = act(&mut control, json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]})).unwrap();
    assert_eq!((result["ok"].as_bool(), result["steps"][0]["effect"].as_str()), (Some(true), Some("changed")));
    assert!(result["notice"].as_str().unwrap().contains("window_not_found"));
}

#[test]
fn numbers_belong_to_one_session_and_one_generation_of_the_window() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    let press: ActArgs = serde_json::from_value(json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]})).unwrap();
    assert_eq!(control.act(&press, "another", &AtomicBool::new(false)).unwrap_err().code, Code::ElementNotFound);
    app.borrow_mut().epoch = 2;
    assert_eq!(observe(&mut control, json!({"window_id": 7, "element": 3})).unwrap_err().code, Code::ObservationExpired);
    let result = control.act(&press, "s", &AtomicBool::new(false)).unwrap();
    assert_eq!(result["steps"][0]["code"], "element_not_found");
    assert!(app.borrow().calls.is_empty());
}

#[test]
fn a_cancelled_request_sends_nothing() {
    let (mut control, app) = setup(mail());
    observe(&mut control, json!({"window_id": 7})).unwrap();
    let press: ActArgs = serde_json::from_value(json!({"window_id": 7, "steps": [{"action": "press", "element": 3}]})).unwrap();
    let refusal = control.act(&press, "s", &AtomicBool::new(true)).unwrap_err();
    assert_eq!((refusal.code, app.borrow().calls.len()), (Code::Cancelled, 0));
}

#[test]
fn sizes_and_times_are_bounded() {
    let (mut control, _) = setup(mail());
    for bad in [json!({"window_id": 7, "max_chars": 10}), json!({"window_id": 7, "max_chars": 30000}), json!({"window_id": 7, "since": "o1", "query": "a"})] {
        assert_eq!(observe(&mut control, bad).unwrap_err().code, Code::InvalidArguments);
    }
    let many: Vec<Value> = (0..21).map(|_| json!({"action": "key", "key": "tab"})).collect();
    for bad in [json!({"window_id": 7, "steps": []}), json!({"window_id": 7, "steps": many}), json!({"window_id": 7, "steps": [{"action": "key", "key": "tab"}], "timeout_ms": 60000})] {
        assert_eq!(act(&mut control, bad).unwrap_err().code, Code::InvalidArguments);
    }
}
