//! Permission messages that name the application the person will see.
#![cfg_attr(not(target_os = "macos"), allow(dead_code))]

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Grant {
    Accessibility,
    ScreenRecording,
}

/// `bundle` is the display name of the running application bundle, if any.
fn message(grant: Grant, bundle: Option<&str>, executable: Option<&str>) -> String {
    let name = bundle.or(executable).unwrap_or("this helper");
    let (code, list, after) = match grant {
        Grant::Accessibility => ("accessibility_permission_required", "Accessibility", "then try again"),
        Grant::ScreenRecording => (
            "screen_recording_permission_required",
            "Screen Recording",
            "then restart the helper: a running process does not receive this grant",
        ),
    };
    format!("{code}: macOS has not granted {list} to '{name}' or to the application that starts it. The person at this computer can enable it in System Settings → Privacy & Security → {list}, {after}.")
}

#[cfg(target_os = "macos")]
pub fn hint(grant: Grant) -> String {
    let executable = std::env::current_exe().ok();
    let executable = executable.as_deref().and_then(|path| path.file_name()).and_then(|name| name.to_str());
    message(grant, crate::native::bundle_name().as_deref(), executable)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hints_name_the_running_application_and_keep_a_stable_code() {
        let text = message(Grant::Accessibility, Some("Example Control"), Some("helper"));
        assert!(text.starts_with("accessibility_permission_required: "));
        assert!(text.contains("'Example Control'") && !text.contains("'helper'"));
        let text = message(Grant::ScreenRecording, None, Some("helper"));
        assert!(text.starts_with("screen_recording_permission_required: "));
        assert!(text.contains("'helper'") && text.contains("restart the helper"));
        assert!(message(Grant::Accessibility, None, None).contains("this helper"));
    }
}
