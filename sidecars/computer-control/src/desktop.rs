//! Engine-free desktop protocol over bounded NDJSON. The caller owns grants.
use crate::outcome::{Code, Refusal};
use crate::window_control::{ActArgs, ObserveArgs, WindowControl};
use crate::{capture, input::InputController};
use anyhow::{anyhow, bail, Context, Result};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde_json::{json, Value};
use std::io::{self, BufRead, Read, Write};
const MAX_REQUEST: usize = 1024 * 1024;
fn text<'a>(v: &'a Value, key: &str) -> Result<&'a str> {
    v.get(key)
        .and_then(Value::as_str)
        .ok_or_else(|| anyhow!("missing {key}"))
}
/// Optional start of a drag, `fromX` and `fromY`, in the same units as x and y.
fn drag_start(v: &Value) -> Result<Option<Value>> {
    match (v.get("fromX").filter(|x| !x.is_null()), v.get("fromY").filter(|y| !y.is_null())) {
        (None, None) => Ok(None),
        (Some(x), Some(y)) => Ok(Some(json!({"x": x, "y": y}))),
        _ => bail!("fromX and fromY must be given together"),
    }
}
fn point(v: &Value, width: u32, height: u32, ox: i32, oy: i32) -> Result<(i32, i32)> {
    let x = v
        .get("x")
        .and_then(Value::as_f64)
        .ok_or_else(|| anyhow!("missing x"))?;
    let y = v
        .get("y")
        .and_then(Value::as_f64)
        .ok_or_else(|| anyhow!("missing y"))?;
    if !x.is_finite() || !y.is_finite() || !(0.0..=1.0).contains(&x) || !(0.0..=1.0).contains(&y) {
        bail!("coordinates outside monitor");
    }
    Ok((
        ox + (x * width.saturating_sub(1) as f64).round() as i32,
        oy + (y * height.saturating_sub(1) as f64).round() as i32,
    ))
}
#[derive(Debug, PartialEq)]
enum ScrollDistance {
    Steps(u32),
    Pixels(u32),
}
/// `amount` counts wheel steps, as it always did here; `pixels` is a distance.
fn scroll_distance(v: &Value) -> Result<ScrollDistance> {
    let number = |name: &str| v.get(name).filter(|value| !value.is_null());
    match (number("amount"), number("pixels")) {
        (Some(_), Some(_)) => bail!("invalid_scroll: pass amount (wheel steps) or pixels, not both"),
        (None, Some(pixels)) => {
            let pixels = pixels.as_u64().filter(|value| (1..=crate::input::MAX_SCROLL_PIXELS as u64).contains(value));
            Ok(ScrollDistance::Pixels(pixels.ok_or_else(|| anyhow!("invalid_scroll: pixels must be from 1 to {}", crate::input::MAX_SCROLL_PIXELS))? as u32))
        }
        (amount, None) => {
            let steps = amount.map_or(Some(3), Value::as_u64).filter(|value| *value <= 100);
            Ok(ScrollDistance::Steps(steps.ok_or_else(|| anyhow!("invalid_scroll: amount is a number of wheel steps up to 100; use pixels for a distance"))? as u32))
        }
    }
}
/// Abilities added to the protocol after its first version. A host offers only
/// what is listed here.
fn capabilities() -> Vec<&'static str> {
    let mut names = vec!["scroll_pixels", "drag_from"];
    if crate::window_control::supported() {
        names.extend(["observe", "act"]);
    }
    names
}
/// Arguments of a window request without the fields of the envelope.
fn window_arguments<T: serde::de::DeserializeOwned>(v: &Value) -> Result<(T, String), Refusal> {
    let invalid = |message: String| Refusal::new(Code::InvalidArguments, message);
    let mut arguments = v.as_object().cloned().unwrap_or_default();
    let scope = match arguments.remove("scope") {
        None | Some(Value::Null) => String::new(),
        Some(Value::String(scope)) if scope.len() <= 128 => scope,
        _ => return Err(invalid("scope must be a text of at most 128 bytes.".into())),
    };
    for name in ["id", "action", "monitorId"] {
        arguments.remove(name);
    }
    let arguments = serde_json::from_value(Value::Object(arguments)).map_err(|error| invalid(format!("{error}. Nothing was sent.")))?;
    Ok((arguments, scope))
}
fn window_request(v: &Value, action: &str, windows: &mut WindowControl) -> Result<Value, Refusal> {
    let running = std::sync::atomic::AtomicBool::new(false);
    if action == "act" {
        let (arguments, scope) = window_arguments::<ActArgs>(v)?;
        return windows.act(&arguments, &scope, &running);
    }
    let (arguments, scope) = window_arguments::<ObserveArgs>(v)?;
    let (mut result, picture) = crate::window_control::observe_with_image(windows, &arguments, &scope, &running)?;
    if let Some(picture) = picture {
        result["image"] = json!({"mimeType": "image/png", "data": STANDARD.encode(picture.png), "width": picture.width, "height": picture.height});
    }
    Ok(result)
}
/// One response line. A refusal keeps its code and says whether anything was sent.
fn respond(v: &Value, controller: &mut Option<InputController>, windows: &mut WindowControl) -> Value {
    let id = v.get("id");
    let action = v.get("action").and_then(Value::as_str).unwrap_or("");
    if matches!(action, "observe" | "act") {
        return match window_request(v, action, windows) {
            Ok(result) => json!({"id": id, "ok": true, "result": result}),
            Err(refusal) => json!({"id": id, "ok": false, "error": refusal.to_string(), "code": refusal.code.as_str(), "sent": refusal.sent.as_str()}),
        };
    }
    match execute(v, controller) {
        Ok(result) => json!({"id": id, "ok": true, "result": result}),
        Err(error) => json!({"id": id, "ok": false, "error": format!("{error:#}")}),
    }
}
fn execute(v: &Value, controller: &mut Option<InputController>) -> Result<Value> {
    let action = text(v, "action")?;
    if action == "hello" {
        return Ok(json!({"protocol":"openagent-desktop/1","version":env!("CARGO_PKG_VERSION"),"platform":std::env::consts::OS,"capabilities":capabilities()}));
    }
    let monitors = xcap::Monitor::all()?;
    if action == "monitors" {
        let mut result = Vec::new();
        for m in monitors {
            result.push(json!({"id":m.id()?.to_string(),"name":m.name()?,"width":m.width()?,"height":m.height()?,"x":m.x()?,"y":m.y()?,"primary":m.is_primary()?}));
        }
        return Ok(json!({"monitors":result}));
    }
    let monitor_id = text(v, "monitorId")?;
    let monitor = monitors
        .into_iter()
        .find(|m| m.id().ok().map(|id| id.to_string()).as_deref() == Some(monitor_id))
        .ok_or_else(|| anyhow!("monitor unavailable"))?;
    if action == "screenshot" {
        let frame = capture::capture_display_region(monitor, None)?;
        return Ok(
            json!({"mimeType":"image/png","data":STANDARD.encode(frame.png()?),"width":frame.reported_width,"height":frame.reported_height,"monitorId":monitor_id}),
        );
    }
    let location = || {
        point(
            v,
            monitor.width()?,
            monitor.height()?,
            monitor.x()?,
            monitor.y()?,
        )
    };
    // Read before anything is sent: a wrong start must not become a drag from
    // wherever the pointer is.
    let from = match drag_start(v)? {
        Some(start) => Some(point(&start, monitor.width()?, monitor.height()?, monitor.x()?, monitor.y()?)?),
        None => None,
    };
    if controller.is_none() {
        *controller = Some(InputController::new()?);
    }
    let c = controller.as_mut().unwrap();
    match action {
        "move" => {
            let (x, y) = location()?;
            c.mouse_move(x, y)?;
        }
        "click" => {
            let at = Some(location()?);
            match v.get("button").and_then(Value::as_str).unwrap_or("left") {
                "left" => c.left_click(at)?,
                "right" => c.right_click(at)?,
                "middle" => c.middle_click(at)?,
                _ => bail!("invalid button"),
            }
        }
        "double_click" => c.double_click(Some(location()?))?,
        "drag" => c.left_click_drag(from, location()?)?,
        "scroll" => {
            let distance = scroll_distance(v)?;
            let at = location()?;
            let direction = text(v, "direction")?;
            match distance {
                ScrollDistance::Steps(steps) => c.scroll_steps(at, direction, steps)?,
                ScrollDistance::Pixels(pixels) => {
                    c.scroll(at, direction, Some(pixels))?;
                }
            }
        }
        "key" => {
            let key = text(v, "key")?;
            if key.len() > 128 {
                bail!("key too long");
            }
            c.key_chord(key)?;
        }
        "type" => {
            let value = text(v, "text")?;
            if value.len() > 65536 {
                bail!("text too long");
            }
            c.type_text(value)?;
        }
        _ => bail!("unknown action"),
    }
    // Sent to whatever is under the pointer or has the focus: not verified here.
    Ok(json!({"ok":true,"route":"global_input","effect":"unverified"}))
}
pub fn serve() -> Result<()> {
    let mut reader = io::stdin().lock();
    let mut writer = io::stdout().lock();
    let mut controller = None;
    let mut windows = WindowControl::default();
    loop {
        let mut line = String::new();
        if reader
            .by_ref()
            .take((MAX_REQUEST + 1) as u64)
            .read_line(&mut line)?
            == 0
        {
            break;
        }
        if line.len() > MAX_REQUEST {
            bail!("desktop request exceeds limit");
        }
        let response = match serde_json::from_str::<Value>(&line) {
            Ok(value) if value.is_object() => respond(&value, &mut controller, &mut windows),
            _ => json!({"ok":false,"error":"invalid request"}),
        };
        writeln!(writer, "{response}").context("desktop response")?;
        writer.flush()?;
    }
    Ok(())
}
#[cfg(test)]
mod tests {
    use super::*;
    fn answer(value: Value) -> Value {
        respond(&value, &mut None, &mut WindowControl::default())
    }
    #[test]
    fn hello_announces_what_this_platform_can_do() {
        let result = answer(json!({"id": "1", "action": "hello"}))["result"].clone();
        assert_eq!(result["protocol"], "openagent-desktop/1");
        let names: Vec<&str> = result["capabilities"].as_array().unwrap().iter().filter_map(Value::as_str).collect();
        assert_eq!(names.contains(&"act"), cfg!(target_os = "macos"));
        assert!(names.contains(&"scroll_pixels"));
    }
    #[test]
    fn a_refused_window_request_carries_a_code_and_what_was_sent() {
        let refused = answer(json!({"id": "1", "action": "act", "window_id": 1, "steps": [{"action": "press", "element": 1, "speed": 2}]}));
        assert_eq!((refused["ok"].as_bool(), refused["code"].as_str(), refused["sent"].as_str()), (Some(false), Some("invalid_arguments"), Some("no")));
        assert!(refused["error"].as_str().unwrap().starts_with("invalid_arguments: ") && refused["error"].as_str().unwrap().contains("speed"));
        assert_eq!(answer(json!({"action": "observe", "scope": 5}))["code"], "invalid_arguments");
    }
    #[cfg(not(target_os = "macos"))]
    #[test]
    fn other_platforms_say_what_to_use_instead() {
        let refused = answer(json!({"action": "observe", "window_id": 1}));
        assert_eq!(refused["code"], "unsupported_platform");
        assert!(refused["error"].as_str().unwrap().contains("computer_capture_window"));
    }
    #[test]
    fn scroll_amount_is_steps_and_pixels_is_a_distance() {
        assert_eq!(scroll_distance(&json!({})).unwrap(), ScrollDistance::Steps(3));
        assert_eq!(scroll_distance(&json!({"amount": 5})).unwrap(), ScrollDistance::Steps(5));
        assert_eq!(scroll_distance(&json!({"pixels": 300})).unwrap(), ScrollDistance::Pixels(300));
        assert!(scroll_distance(&json!({"amount": 300})).unwrap_err().to_string().contains("use pixels"));
        for bad in [json!({"pixels": 0}), json!({"pixels": 10001}), json!({"amount": -1}), json!({"amount": 1, "pixels": 1})] {
            assert!(scroll_distance(&bad).is_err(), "{bad}");
        }
    }
    #[test]
    fn a_drag_start_needs_both_coordinates() {
        assert_eq!(drag_start(&json!({"x": 1, "y": 1})).unwrap(), None);
        assert_eq!(drag_start(&json!({"fromX": 0.5, "fromY": 0})).unwrap(), Some(json!({"x": 0.5, "y": 0})));
        assert!(drag_start(&json!({"fromX": 0.5})).is_err());
    }
    #[test]
    fn normalized_coordinates_are_display_relative_and_bounded() {
        assert_eq!(
            point(&json!({"x":1,"y":0}), 800, 600, -800, 100).unwrap(),
            (-1, 100)
        );
        assert!(point(&json!({"x":-0.1,"y":0}), 800, 600, 0, 0).is_err());
    }
}
