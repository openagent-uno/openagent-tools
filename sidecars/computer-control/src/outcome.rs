//! Stable refusal codes and result vocabulary shared by every targeted operation.
//!
//! A refusal always says whether something already reached the target, so a
//! caller never has to guess whether repeating the action is safe.

use serde_json::{json, Value};

macro_rules! codes {
    ($($variant:ident => $text:literal),+ $(,)?) => {
        #[derive(Debug, Clone, Copy, PartialEq, Eq)]
        pub enum Code { $($variant),+ }
        impl Code {
            pub const ALL: &'static [Code] = &[$(Code::$variant),+];
            pub fn as_str(self) -> &'static str {
                match self { $(Code::$variant => $text),+ }
            }
            pub fn parse(text: &str) -> Option<Self> {
                Self::ALL.iter().copied().find(|code| code.as_str() == text)
            }
        }
    };
}

codes! {
    InvalidArguments => "invalid_arguments",
    InvalidKey => "invalid_key",
    UnsupportedPlatform => "unsupported_platform",
    AccessibilityPermission => "accessibility_permission_required",
    WindowNotFound => "window_not_found",
    WindowNotReadable => "window_not_readable",
    WindowAmbiguous => "window_ambiguous",
    WindowNotVisible => "window_not_visible",
    ObservationExpired => "observation_expired",
    ElementNotFound => "element_not_found",
    ElementGone => "element_gone",
    ElementChanged => "element_changed",
    ElementNotVisible => "element_not_visible",
    ElementDisabled => "element_disabled",
    ActionNotOffered => "action_not_offered",
    SecureField => "secure_field",
    NeedsForeground => "needs_foreground",
    ForegroundNotConfirmed => "foreground_not_confirmed",
    MenuItemNotFound => "menu_item_not_found",
    AppNotResponding => "app_not_responding",
    WaitTimeout => "wait_timeout",
    TimeBudget => "time_budget",
    Cancelled => "cancelled",
    OutcomeUnknown => "outcome_unknown",
    OperationFailed => "operation_failed",
}

/// Whether the target may already have received something.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Sent {
    No,
    Partial,
    Unknown,
}

impl Sent {
    pub fn as_str(self) -> &'static str {
        match self {
            Sent::No => "no",
            Sent::Partial => "partial",
            Sent::Unknown => "unknown",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Refusal {
    pub code: Code,
    pub message: String,
    pub sent: Sent,
}

impl Refusal {
    /// Refused before anything reached the target.
    pub fn new(code: Code, message: impl Into<String>) -> Self {
        Self { code, message: message.into(), sent: Sent::No }
    }
    pub fn unknown(message: impl Into<String>) -> Self {
        Self { code: Code::OutcomeUnknown, message: message.into(), sent: Sent::Unknown }
    }
    pub fn sent(mut self, sent: Sent) -> Self {
        self.sent = sent;
        self
    }
    pub fn json(&self) -> Value {
        json!({"ok": false, "code": self.code.as_str(), "message": self.message, "sent": self.sent.as_str()})
    }
}

impl std::fmt::Display for Refusal {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(formatter, "{}: {}", self.code.as_str(), self.message)
    }
}
impl std::error::Error for Refusal {}

/// How an action was delivered.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Route {
    /// The application performed a published accessibility action.
    Accessibility,
    /// Events were posted to the target process only.
    ProcessEvent,
    /// The window was brought to the front because the caller asked for it.
    Foreground,
    /// System-wide mouse and keyboard, as if the person used them.
    GlobalInput,
}

impl Route {
    pub fn as_str(self) -> &'static str {
        match self {
            Route::Accessibility => "accessibility",
            Route::ProcessEvent => "process_event",
            Route::Foreground => "foreground",
            Route::GlobalInput => "global_input",
        }
    }
}

/// What was seen after an action. Only the first two are evidence.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Effect {
    /// The target element itself now shows the requested state.
    Confirmed,
    /// Something in the window changed after the action.
    Changed,
    /// Nothing visible changed; the action may not have worked.
    NoneSeen,
    /// The caller cannot know from this result.
    Unverified,
}

impl Effect {
    pub fn as_str(self) -> &'static str {
        match self {
            Effect::Confirmed => "confirmed",
            Effect::Changed => "changed",
            Effect::NoneSeen => "none_seen",
            Effect::Unverified => "unverified",
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn codes_are_unique_lowercase_identifiers() {
        let mut seen = std::collections::HashSet::new();
        for code in Code::ALL {
            let text = code.as_str();
            assert!(seen.insert(text), "duplicate {text}");
            assert!(text.chars().all(|c| c.is_ascii_lowercase() || c == '_'));
            assert_eq!(Code::parse(text), Some(*code));
        }
    }

    #[test]
    fn a_refusal_names_the_code_and_whether_anything_was_sent() {
        let refusal = Refusal::new(Code::ElementDisabled, "The button is disabled.");
        assert_eq!(refusal.to_string(), "element_disabled: The button is disabled.");
        assert_eq!(refusal.json()["sent"], "no");
        assert_eq!(Refusal::unknown("x").json()["code"], "outcome_unknown");
        assert_eq!(Refusal::unknown("x").json()["sent"], "unknown");
        assert_eq!(refusal.sent(Sent::Partial).json()["sent"], "partial");
    }
}
