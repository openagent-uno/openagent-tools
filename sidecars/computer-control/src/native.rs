//! Thin bridge to the native macOS primitives in `native_window.m`.
#![cfg_attr(not(target_os = "macos"), allow(dead_code))]

use crate::chord::LayoutKey;
use crate::outcome::{Code, Refusal};
use serde_json::Value;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Instant;

/// Limits shared by every native call of one request.
#[derive(Clone, Copy)]
pub struct Limits<'a> {
    pub cancelled: &'a AtomicBool,
    pub deadline: Instant,
}

impl Limits<'_> {
    pub fn check(&self) -> Result<(), Refusal> {
        if self.cancelled.load(Ordering::SeqCst) {
            return Err(Refusal::new(Code::Cancelled, "The request was cancelled before this step. Nothing was sent."));
        }
        if Instant::now() >= self.deadline {
            return Err(Refusal::new(Code::TimeBudget, "The time limit ended before this step. Nothing was sent."));
        }
        Ok(())
    }
}

/// Turn a native error object into a refusal. An unknown code is never hidden.
pub fn refusal(value: &Value) -> Option<Refusal> {
    use crate::outcome::Sent;
    let error = value.get("error")?;
    let text = |name: &str| error.get(name).and_then(Value::as_str).unwrap_or("");
    let code = Code::parse(text("code")).unwrap_or(Code::OperationFailed);
    let message = if code == Code::AccessibilityPermission { permission_message() } else { text("message").to_string() };
    let sent = match text("sent") { "partial" => Sent::Partial, "unknown" => Sent::Unknown, _ => Sent::No };
    Some(Refusal::new(code, message).sent(sent))
}

fn permission_message() -> String {
    #[cfg(target_os = "macos")]
    {
        let text = crate::permission::hint(crate::permission::Grant::Accessibility);
        text.split_once(": ").map(|(_, message)| message.to_string()).unwrap_or(text)
    }
    #[cfg(not(target_os = "macos"))]
    "Accessibility access is required.".into()
}

fn decode_layout(entries: &[u64]) -> Vec<LayoutKey> {
    entries
        .iter()
        .filter_map(|entry| {
            Some(LayoutKey {
                code: (entry & 0xFF) as u16,
                shift: entry >> 8 & 1 == 1,
                alt: entry >> 9 & 1 == 1,
                character: char::from_u32((entry >> 16) as u32)?,
            })
        })
        .collect()
}

#[cfg(target_os = "macos")]
mod mac {
    use super::*;
    use std::ffi::{c_char, c_void, CStr, CString};

    extern "C" {
        fn oa_window_request(json: *const c_char, context: *mut c_void, cancelled: extern "C" fn(*mut c_void) -> bool, budget_ms: f64) -> *mut c_char;
        fn oa_window_free(text: *mut c_char);
        fn oa_keyboard_layout(output: *mut u64, capacity: std::ffi::c_ulong) -> std::ffi::c_ulong;
        fn oa_cursor_position(x: *mut f64, y: *mut f64) -> i32;
        fn oa_global_scroll(dx: i32, dy: i32) -> i32;
        fn oa_bundle_name() -> *mut c_char;
    }

    fn take(text: *mut c_char) -> Option<String> {
        if text.is_null() {
            return None;
        }
        let value = unsafe { CStr::from_ptr(text) }.to_string_lossy().into_owned();
        unsafe { oa_window_free(text) };
        Some(value)
    }

    pub fn request(value: &Value, limits: Limits) -> Result<Value, Refusal> {
        extern "C" fn check(context: *mut c_void) -> bool {
            unsafe { &*(context as *const AtomicBool) }.load(Ordering::SeqCst)
        }
        limits.check()?;
        let budget = limits.deadline.saturating_duration_since(Instant::now()).as_secs_f64() * 1000.0;
        let text = CString::new(value.to_string()).map_err(|_| Refusal::new(Code::InvalidArguments, "Text cannot contain a null character."))?;
        let result = take(unsafe { oa_window_request(text.as_ptr(), limits.cancelled as *const AtomicBool as *mut c_void, check, budget) });
        let result: Value = result.and_then(|text| serde_json::from_str(&text).ok()).ok_or_else(|| Refusal::unknown("The native operation failed without an answer. Observe the window before repeating it."))?;
        match refusal(&result) {
            Some(refusal) => Err(refusal),
            None => Ok(result),
        }
    }

    pub fn keyboard_layout() -> Vec<LayoutKey> {
        let mut entries = [0u64; 256];
        let count = unsafe { oa_keyboard_layout(entries.as_mut_ptr(), entries.len() as std::ffi::c_ulong) } as usize;
        decode_layout(&entries[..count.min(entries.len())])
    }

    pub fn cursor_position() -> anyhow::Result<(i32, i32)> {
        let (mut x, mut y) = (0.0, 0.0);
        anyhow::ensure!(unsafe { oa_cursor_position(&mut x, &mut y) } == 0, "the pointer position cannot be read");
        Ok((x.floor() as i32, y.floor() as i32))
    }

    pub fn global_scroll(dx: i32, dy: i32) -> anyhow::Result<()> {
        anyhow::ensure!(unsafe { oa_global_scroll(dx, dy) } == 0, "the scroll event could not be created; nothing was sent");
        Ok(())
    }

    pub fn bundle_name() -> Option<String> {
        take(unsafe { oa_bundle_name() })
    }
}
#[cfg(target_os = "macos")]
pub use mac::*;

#[cfg(test)]
mod tests {
    use super::*;

    /// Rules only: this operation makes no system call.
    #[cfg(target_os = "macos")]
    fn matched(number: u32, ax: Value, cg: Value) -> Result<(u64, String), Code> {
        let limits = Limits { cancelled: &AtomicBool::new(false), deadline: Instant::now() + std::time::Duration::from_secs(5) };
        request(&serde_json::json!({"op": "match", "window_id": number, "ax": ax, "cg": cg}), limits)
            .map(|found| (found["index"].as_u64().unwrap(), found["binding"].as_str().unwrap().to_string()))
            .map_err(|refusal| refusal.code)
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn a_window_needs_a_unique_match_in_both_inventories() {
        use serde_json::json;
        let ax = json!([{"frame": [0, 0, 500, 400], "title": "A"}, {"frame": [10, 10, 500, 400], "title": "B"}]);
        let cg = json!([{"number": 1, "frame": [0, 0, 500, 400], "title": "A"}, {"number": 2, "frame": [10, 10, 500, 400], "title": "B"}]);
        assert_eq!(matched(2, ax.clone(), cg), Ok((1, "geometry".into())));
        // Window titles are unknown without the Screen Recording permission.
        assert_eq!(matched(2, ax, json!([{"number": 2, "frame": [10, 10, 500, 400], "title": ""}])), Ok((1, "geometry".into())));
        let twins = json!([{"frame": [0, 0, 500, 400], "title": "A"}, {"frame": [0, 0, 500, 400], "title": "A"}]);
        let both = json!([{"number": 5, "frame": [0, 0, 500, 400], "title": "A"}, {"number": 4, "frame": [0, 0, 500, 400], "title": "A"}]);
        assert_eq!(matched(4, twins.clone(), both), Err(Code::WindowAmbiguous));
        assert_eq!(matched(4, twins, json!([{"number": 4, "frame": [0, 0, 500, 400], "title": "A"}])), Err(Code::WindowAmbiguous));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn incomplete_or_reordered_window_lists_never_redirect_an_action() {
        let a = json!({"number": 1, "frame": [100, 100, 400, 500], "title": "Target"});
        let b = json!({"number": 2, "frame": [100, 100, 400, 500], "title": "Other"});
        let windows = json!([a, b]);
        assert_eq!(matched(1, json!([b, a]), windows.clone()), Ok((1, "geometry".into())));
        assert_eq!(matched(1, json!([b]), windows), Err(Code::WindowNotReadable));
        let unnamed = json!([{"number": 1, "frame": a["frame"], "title": ""}, {"number": 2, "frame": b["frame"], "title": ""}]);
        assert_eq!(matched(1, json!([b, a]), unnamed.clone()), Err(Code::WindowAmbiguous));
        assert_eq!(matched(1, json!([b]), unnamed), Err(Code::WindowAmbiguous));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn app_decorated_ax_titles_still_require_a_unique_pair() {
        let cg = |number, title: &str| json!({"number": number, "frame": [100, 100, 500, 300], "title": title});
        let ax = |title: &str| json!({"frame": [100, 100, 500, 300], "title": title, "owner": "Example Browser"});
        let pair = json!([cg(10, "One"), cg(11, "Two")]);
        let one = ax("One - Example Browser");
        let two = ax("Two - Example Browser - Work");
        assert_eq!(matched(10, json!([two, one]), pair.clone()), Ok((1, "geometry".into())));
        assert_eq!(matched(11, json!([two, one]), pair.clone()), Ok((0, "geometry".into())));
        assert_eq!(matched(10, json!([two]), pair.clone()), Err(Code::WindowNotReadable));
        assert_eq!(matched(10, json!([ax("One - Example Browser Fake")]), pair.clone()), Err(Code::WindowNotReadable));
        assert_eq!(matched(10, json!([ax("One - Different Owner")]), pair.clone()), Err(Code::WindowNotReadable));
        // A tab can have a literal title equal to another tab's decorated title.
        let collision = json!([cg(10, "One"), cg(11, "One - Example Browser")]);
        for id in [10, 11] {
            assert_eq!(matched(id, json!([one]), collision.clone()), Err(Code::WindowAmbiguous));
        }
        assert_eq!(matched(10, json!([one, ax("One")]), pair.clone()), Err(Code::WindowAmbiguous));
        assert_eq!(matched(10, json!([one]), json!([cg(10, "One"), cg(11, "")])), Err(Code::WindowAmbiguous));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn a_window_shown_reduced_is_still_found_but_never_guessed() {
        use serde_json::json;
        // Measured: a 520 by 468 window reported as 124 by 112.
        let ax = json!([{"frame": [300, 200, 520, 468], "title": "A"}, {"frame": [0, 0, 520, 468], "title": "B"}]);
        let small = |title: &str| json!([{"number": 1, "frame": [20, 90, 124, 112], "title": title}, {"number": 2, "frame": [20, 300, 124, 112], "title": "B"}]);
        assert_eq!(matched(1, ax.clone(), small("A")), Ok((0, "shape".into())));
        assert_eq!(matched(1, ax.clone(), small("C")), Err(Code::WindowNotReadable));
        // A displaced window of the same size, or just a similar shape without a title, is insufficient.
        assert_eq!(matched(1, json!([ax[0]]), json!([{"number": 1, "frame": [20, 90, 520, 468], "title": "A"}])), Err(Code::WindowNotReadable));
        assert_eq!(matched(1, json!([ax[0]]), json!([{"number": 1, "frame": [20, 90, 124, 112], "title": ""}])), Err(Code::WindowNotReadable));
        // Another shape or an unlisted window is another window.
        assert_eq!(matched(1, ax.clone(), json!([{"number": 1, "frame": [20, 90, 300, 112], "title": "A"}])), Err(Code::WindowNotReadable));
        assert_eq!(matched(1, ax, json!([{"number": 1, "frame": [20, 90, 124, 112], "title": ""}])), Err(Code::WindowNotReadable));
    }

    use crate::outcome::Sent;
    use serde_json::json;
    use std::time::Duration;

    #[test]
    fn native_errors_keep_their_code_and_what_was_sent() {
        let error = refusal(&json!({"error": {"code": "needs_foreground", "message": "m", "sent": "partial"}})).unwrap();
        assert_eq!((error.code, error.sent, error.message.as_str()), (Code::NeedsForeground, Sent::Partial, "m"));
        assert_eq!(refusal(&json!({"error": {"code": "new_one", "message": "m"}})).unwrap().code, Code::OperationFailed);
        assert!(refusal(&json!({"status": "accepted"})).is_none());
        assert!(!refusal(&json!({"error": {"code": "accessibility_permission_required", "message": ""}})).unwrap().message.is_empty());
    }

    #[test]
    fn layout_entries_decode_to_keys() {
        let keys = decode_layout(&[43 | 1 << 8 | (';' as u64) << 16, 33 | 1 << 9 | ('[' as u64) << 16]);
        assert_eq!(keys[0], LayoutKey { code: 43, shift: true, alt: false, character: ';' });
        assert_eq!(keys[1], LayoutKey { code: 33, shift: false, alt: true, character: '[' });
    }

    #[test]
    fn an_ended_request_starts_nothing() {
        let cancelled = AtomicBool::new(true);
        let later = Instant::now() + Duration::from_secs(1);
        assert_eq!(Limits { cancelled: &cancelled, deadline: later }.check().unwrap_err().code, Code::Cancelled);
        cancelled.store(false, Ordering::SeqCst);
        assert!(Limits { cancelled: &cancelled, deadline: later }.check().is_ok());
        assert_eq!(Limits { cancelled: &cancelled, deadline: Instant::now() }.check().unwrap_err().code, Code::TimeBudget);
    }
}
