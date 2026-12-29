//! Input actions (keyboard + mouse) backed by enigo.
//! enigo uses: CGEvent (macOS), XTest or Wayland portal (Linux), SendInput (Windows).

use anyhow::{anyhow, Context, Result};
use enigo::{Axis, Button, Coordinate, Direction, Enigo, Keyboard, Mouse, Settings};

#[cfg(target_os = "macos")]
fn accessibility_hint() -> anyhow::Error {
    anyhow!(crate::permission::hint(crate::permission::Grant::Accessibility))
}

#[cfg(target_os = "macos")]
fn is_accessibility_error(e: &anyhow::Error) -> bool {
    let s = format!("{e:#}").to_lowercase();
    s.contains("accessibility")
        || s.contains("not trusted")
        || s.contains("axiserror")
        || s.contains("permission")
}

/// Ask macOS TCC for Accessibility permission, triggering the system
/// prompt if the permission hasn't been recorded yet.
///
/// enigo's ``Enigo::new()`` on macOS calls the **non-prompting**
/// ``AXIsProcessTrusted()`` API, so when the permission is missing it
/// silently returns ``NoPermission`` and no prompt ever fires — the
/// binary never lands in System Settings → Privacy & Security →
/// Accessibility, and the user has no way to grant it through the UI.
///
/// This helper calls ``AXIsProcessTrustedWithOptions`` with
/// ``kAXTrustedCheckOptionPrompt = true``, which:
///   - returns the current trust state (same as the non-prompting form), AND
///   - asynchronously shows the "openagent-computer-control wants to
///     control your computer" dialog the first time it's invoked by a
///     given code signature, AND
///   - registers the binary in the Accessibility list so the toggle
///     appears even if the user dismisses the prompt without clicking
///     "Open System Settings".
///
/// The registered TCC identity is whatever the binary is signed as —
/// ``com.openagent.computer-control`` with Team B4KWCQFY8V, per the
/// CI signing step. That identity is stable across releases (enforced
/// by ``codesign --identifier``), so a grant granted once persists.
#[cfg(target_os = "macos")]
fn request_accessibility() -> bool {
    macos_accessibility_client::accessibility::application_is_trusted_with_prompt()
}

#[cfg(not(target_os = "macos"))]
fn request_accessibility() -> bool {
    true
}

use crate::keys;

pub struct InputController {
    enigo: Enigo,
    // Enigo 0.5 caches the extra X11 keycodes it creates. Layout reloads can
    // remove those bindings while this MCP process remains alive. Keep text
    // transactions independent of that stale cache, without clipboard access.
    #[cfg(target_os = "linux")]
    text_connection: Option<Enigo>,
}

fn input_settings() -> Settings {
    #[allow(unused_mut)]
    let mut settings = Settings::default();
    #[cfg(target_os = "linux")]
    {
        settings.x11_display = nonempty_env("DISPLAY");
        settings.wayland_display = nonempty_env("WAYLAND_DISPLAY");
    }
    settings
}

#[cfg(any(target_os = "linux", test))]
fn fresh_text_connection<T, E>(
    current: &mut Option<T>,
    connect: impl FnOnce() -> std::result::Result<T, E>,
) -> std::result::Result<&mut T, E> {
    // Drop BEFORE taking the new keymap snapshot: the previous Enigo's Drop
    // releases its temporary mappings. Reversing this order invalidates the
    // replacement's freshly captured map. A connection error leaves no stale
    // instance that could report successful typing while dropping characters.
    *current = None;
    *current = Some(connect()?);
    Ok(current.as_mut().expect("connection just initialized"))
}

impl InputController {
    pub fn new() -> Result<Self> {
        // Trigger the TCC prompt FIRST on macOS. If permission is
        // missing, this both surfaces a user-visible dialog and
        // registers the binary in System Settings; the caller then
        // sees a clean permission error without enigo
        // ever being touched.
        #[cfg(target_os = "macos")]
        {
            if !request_accessibility() {
                return Err(accessibility_hint());
            }
        }

        let settings = input_settings();
        let enigo = match Enigo::new(&settings) {
            Ok(e) => e,
            Err(e) => {
                #[cfg(target_os = "macos")]
                if matches!(e, enigo::NewConError::NoPermission) {
                    return Err(accessibility_hint());
                }
                // Fallback: string heuristic for any other permission-related error message
                let err: anyhow::Error = e.into();
                #[cfg(target_os = "macos")]
                if is_accessibility_error(&err) {
                    return Err(accessibility_hint());
                }
                return Err(err.context("enigo init failed"));
            }
        };
        Ok(Self {
            enigo,
            #[cfg(target_os = "linux")]
            text_connection: None,
        })
    }

    pub fn type_text(&mut self, text: &str) -> Result<()> {
        #[cfg(target_os = "linux")]
        {
            let connection = fresh_text_connection(&mut self.text_connection, || {
                Enigo::new(&input_settings()).context("text input connection failed")
            })?;
            connection.text(text).context("enigo.text")?;
        }
        #[cfg(not(target_os = "linux"))]
        self.enigo.text(text).context("enigo.text")?;
        Ok(())
    }

    pub fn key_chord(&mut self, spec: &str) -> Result<()> {
        // The whole chord is resolved first: an unknown key sends nothing.
        let refused = |error: String| anyhow!("invalid_key: {error}; nothing was sent");
        let keys = keys::parse(spec).map_err(refused)?;
        #[cfg(target_os = "macos")]
        let keys = keys::on_layout(&keys, &crate::native::keyboard_layout()).map_err(refused)?;
        press_chord(&keys, |key, direction| Ok(self.enigo.key(key, direction)?))
    }

    pub fn mouse_move(&mut self, x: i32, y: i32) -> Result<()> {
        self.enigo
            .move_mouse(x, y, Coordinate::Abs)
            .context("move_mouse")?;
        Ok(())
    }

    /// macOS reads the pointer without this controller and its permission.
    #[cfg(not(target_os = "macos"))]
    pub fn cursor_position(&self) -> Result<(i32, i32)> {
        self.enigo.location().context("enigo.location")
    }

    pub fn left_click(&mut self, at: Option<(i32, i32)>) -> Result<()> {
        if let Some((x, y)) = at {
            self.mouse_move(x, y)?;
        }
        self.enigo
            .button(Button::Left, Direction::Click)
            .context("left click")?;
        Ok(())
    }

    pub fn right_click(&mut self, at: Option<(i32, i32)>) -> Result<()> {
        if let Some((x, y)) = at {
            self.mouse_move(x, y)?;
        }
        self.enigo
            .button(Button::Right, Direction::Click)
            .context("right click")?;
        Ok(())
    }

    pub fn middle_click(&mut self, at: Option<(i32, i32)>) -> Result<()> {
        if let Some((x, y)) = at {
            self.mouse_move(x, y)?;
        }
        self.enigo
            .button(Button::Middle, Direction::Click)
            .context("middle click")?;
        Ok(())
    }

    pub fn double_click(&mut self, at: Option<(i32, i32)>) -> Result<()> {
        if let Some((x, y)) = at {
            self.mouse_move(x, y)?;
        }
        self.enigo.button(Button::Left, Direction::Click)?;
        self.enigo.button(Button::Left, Direction::Click)?;
        Ok(())
    }

    /// Drag from a point, or from where the pointer is, with the moves in between
    /// that sliders, selections and drop targets wait for.
    pub fn left_click_drag(&mut self, from: Option<(i32, i32)>, to: (i32, i32)) -> Result<()> {
        let start = match from {
            Some(from) => {
                self.mouse_move(from.0, from.1)?;
                from
            }
            None => self.enigo.location().context("drag start")?,
        };
        drag_along(&drag_path(start, to), |step| match step {
            DragStep::Press => self.enigo.button(Button::Left, Direction::Press).context("drag press"),
            DragStep::Move(x, y) => {
                std::thread::sleep(std::time::Duration::from_millis(8));
                self.mouse_move(x, y)
            }
            DragStep::Release => self.enigo.button(Button::Left, Direction::Release).context("drag release"),
        })
    }

    /// Scroll by a distance in pixels (default 300).
    pub fn scroll(&mut self, at: (i32, i32), direction: &str, pixels: Option<u32>) -> Result<Scrolled> {
        let direction = ScrollDirection::parse(direction)?;
        let pixels = scroll_pixels(pixels)?;
        self.mouse_move(at.0, at.1)?;
        #[cfg(target_os = "macos")]
        {
            let (dx, dy) = direction.delta(pixels as i32);
            crate::native::global_scroll(dx, dy)?;
            Ok(Scrolled { pixels, wheel_steps: None })
        }
        #[cfg(not(target_os = "macos"))]
        {
            // These systems accept whole wheel steps only.
            let steps = wheel_steps(pixels);
            self.wheel(direction, steps)?;
            Ok(Scrolled { pixels, wheel_steps: Some(steps) })
        }
    }

    /// Scroll by whole wheel steps, the unit of the desktop stdio `amount` argument.
    pub fn scroll_steps(&mut self, at: (i32, i32), direction: &str, steps: u32) -> Result<()> {
        let direction = ScrollDirection::parse(direction)?;
        self.mouse_move(at.0, at.1)?;
        self.wheel(direction, steps)
    }

    fn wheel(&mut self, direction: ScrollDirection, steps: u32) -> Result<()> {
        let (dx, dy) = direction.delta(steps as i32);
        if dy != 0 {
            self.enigo.scroll(dy, Axis::Vertical)?;
        } else {
            self.enigo.scroll(dx, Axis::Horizontal)?;
        }
        Ok(())
    }
}

/// Press in order and release in reverse. A failed press releases what is
/// already down, otherwise a modifier stays held for the person at the machine.
fn press_chord<K: Copy>(keys: &[K], mut send: impl FnMut(K, Direction) -> Result<()>) -> Result<()> {
    let mut pressed = Vec::with_capacity(keys.len());
    let mut failure = None;
    for key in keys {
        if let Err(error) = send(*key, Direction::Press) {
            failure = Some(error.context("key press"));
            break;
        }
        pressed.push(*key);
    }
    for key in pressed.into_iter().rev() {
        if let Err(error) = send(key, Direction::Release) {
            failure.get_or_insert(error.context("key release"));
        }
    }
    failure.map_or(Ok(()), Err)
}

pub const DEFAULT_SCROLL_PIXELS: u32 = 300;
pub const MAX_SCROLL_PIXELS: u32 = 10_000;
/// Distance most applications move for one wheel step.
#[cfg(any(not(target_os = "macos"), test))]
const PIXELS_PER_WHEEL_STEP: u32 = 100;

/// What a pixel scroll became on this system.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Scrolled {
    pub pixels: u32,
    pub wheel_steps: Option<u32>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ScrollDirection {
    Up,
    Down,
    Left,
    Right,
}

impl ScrollDirection {
    pub fn parse(text: &str) -> Result<Self> {
        match text.to_ascii_lowercase().as_str() {
            "up" => Ok(Self::Up),
            "down" => Ok(Self::Down),
            "left" => Ok(Self::Left),
            "right" => Ok(Self::Right),
            other => Err(anyhow!("invalid_scroll: direction must be up, down, left or right, not '{other}'")),
        }
    }
    /// Horizontal and vertical movement; down and right are positive.
    pub fn delta(self, amount: i32) -> (i32, i32) {
        match self {
            Self::Up => (0, -amount),
            Self::Down => (0, amount),
            Self::Left => (-amount, 0),
            Self::Right => (amount, 0),
        }
    }
}

pub fn scroll_pixels(requested: Option<u32>) -> Result<u32> {
    let pixels = requested.unwrap_or(DEFAULT_SCROLL_PIXELS);
    if !(1..=MAX_SCROLL_PIXELS).contains(&pixels) {
        return Err(anyhow!("invalid_scroll: the distance is in pixels, from 1 to {MAX_SCROLL_PIXELS}; nothing was scrolled"));
    }
    Ok(pixels)
}

#[cfg(any(not(target_os = "macos"), test))]
fn wheel_steps(pixels: u32) -> u32 {
    ((pixels + PIXELS_PER_WHEEL_STEP / 2) / PIXELS_PER_WHEEL_STEP).max(1)
}

#[cfg(target_os = "linux")]
fn nonempty_env(name: &str) -> Option<String> {
    std::env::var(name).ok().filter(|value| !value.is_empty())
}

/// Parse the scroll `text` argument from the MCP call, e.g. "down" or "down:500".
pub fn parse_scroll_text(text: &str) -> Result<(&str, Option<u32>)> {
    let mut parts = text.splitn(2, ':');
    let dir = parts
        .next()
        .ok_or_else(|| anyhow!("scroll direction required"))?;
    if dir.is_empty() {
        return Err(anyhow!("scroll direction required"));
    }
    let amount = match parts.next() {
        None => None,
        Some(s) => {
            let n: u32 = s
                .parse()
                .map_err(|_| anyhow!("invalid scroll amount: {s}"))?;
            if n == 0 {
                return Err(anyhow!("invalid scroll amount: {s}"));
            }
            Some(n)
        }
    };
    Ok((dir, amount))
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum DragStep {
    Press,
    Move(i32, i32),
    Release,
}

/// Points after the start, ending exactly at `to`: 4 to 40 of them.
fn drag_path(from: (i32, i32), to: (i32, i32)) -> Vec<(i32, i32)> {
    let (dx, dy) = ((to.0 - from.0) as f64, (to.1 - from.1) as f64);
    let count = (dx.hypot(dy) / 15.0).ceil().clamp(4.0, 40.0) as i32;
    let at = |start: i32, distance: f64, step: i32| start + (distance * step as f64 / count as f64).round() as i32;
    (1..=count).map(|step| (at(from.0, dx, step), at(from.1, dy, step))).collect()
}

/// Release even when a move failed: a held button outlives this call.
fn drag_along(path: &[(i32, i32)], mut run: impl FnMut(DragStep) -> Result<()>) -> Result<()> {
    run(DragStep::Press)?;
    let moved = path.iter().try_for_each(|(x, y)| run(DragStep::Move(*x, *y)));
    run(DragStep::Release)?;
    moved
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_drag_moves_in_steps_and_always_releases_the_button() {
        let path = drag_path((10, 10), (310, 10));
        assert_eq!((path.len(), path[0], *path.last().unwrap()), (20, (25, 10), (310, 10)));
        assert_eq!((drag_path((0, 0), (1, 1)).len(), drag_path((0, 0), (9000, -9000)).len()), (4, 40));
        let mut done = Vec::new();
        let failed = drag_along(&path, |step| {
            done.push(step);
            if done.len() == 3 { Err(anyhow!("blocked")) } else { Ok(()) }
        });
        assert!(failed.is_err());
        assert_eq!(done, [DragStep::Press, DragStep::Move(25, 10), DragStep::Move(40, 10), DragStep::Release]);
    }

    #[test]
    fn text_connection_drops_owned_mapping_before_refreshing_the_snapshot() {
        use std::{cell::RefCell, rc::Rc};
        struct OwnedMapping(Rc<RefCell<Vec<&'static str>>>);
        impl Drop for OwnedMapping {
            fn drop(&mut self) {
                self.0.borrow_mut().push("drop old mapping");
            }
        }
        let events = Rc::new(RefCell::new(Vec::new()));
        let mut current = Some(OwnedMapping(events.clone()));
        let result: Result<_, ()> = fresh_text_connection(&mut current, || {
            events.borrow_mut().push("capture fresh map");
            Ok(OwnedMapping(events.clone()))
        });
        assert!(result.is_ok());
        assert_eq!(*events.borrow(), ["drop old mapping", "capture fresh map"]);
    }

    #[test]
    fn failed_text_refresh_cannot_reuse_the_stale_connection() {
        let mut current = Some("stale map");
        assert!(fresh_text_connection(&mut current, || Err::<&str, _>("disconnected")).is_err());
        assert!(current.is_none());
        assert_eq!(
            *fresh_text_connection(&mut current, || Ok::<_, &str>("fresh map")).unwrap(),
            "fresh map"
        );
    }

    #[test]
    fn a_failed_press_releases_the_keys_already_down() {
        let mut events = Vec::new();
        let result = press_chord(&["ctrl", "shift", "bad", "a"], |key, direction| {
            if key == "bad" { return Err(anyhow!("no such key")); }
            events.push((key, direction));
            Ok(())
        });
        assert!(result.is_err());
        use Direction::{Press, Release};
        assert_eq!(events, [("ctrl", Press), ("shift", Press), ("shift", Release), ("ctrl", Release)]);
    }

    #[test]
    fn a_failed_release_still_releases_the_other_keys() {
        let mut released = Vec::new();
        let result = press_chord(&["ctrl", "shift", "a"], |key, direction| {
            if direction == Direction::Release {
                released.push(key);
                if key == "shift" { return Err(anyhow!("release failed")); }
            }
            Ok(())
        });
        assert!(result.is_err());
        assert_eq!(released, ["a", "shift", "ctrl"]);
    }

    #[test]
    fn scroll_distance_is_pixels_bounded_and_never_passed_on_as_wheel_steps() {
        assert_eq!(scroll_pixels(None).unwrap(), 300);
        assert_eq!(scroll_pixels(Some(10_000)).unwrap(), 10_000);
        assert!(scroll_pixels(Some(0)).is_err());
        assert!(scroll_pixels(Some(10_001)).unwrap_err().to_string().contains("pixels"));
        // The default used to become 300 wheel steps, the end of most pages.
        assert_eq!(wheel_steps(300), 3);
        assert_eq!(wheel_steps(1), 1);
        assert_eq!(wheel_steps(10_000), 100);
    }

    #[test]
    fn scroll_directions_have_one_sign_convention() {
        assert_eq!(ScrollDirection::parse("Down").unwrap().delta(5), (0, 5));
        assert_eq!(ScrollDirection::parse("up").unwrap().delta(5), (0, -5));
        assert_eq!(ScrollDirection::parse("left").unwrap().delta(5), (-5, 0));
        assert_eq!(ScrollDirection::parse("right").unwrap().delta(5), (5, 0));
        assert!(ScrollDirection::parse("sideways").is_err());
    }

    #[test]
    fn scroll_text_parses_direction_only() {
        assert_eq!(parse_scroll_text("down").unwrap(), ("down", None));
        assert_eq!(parse_scroll_text("up").unwrap(), ("up", None));
    }

    #[test]
    fn scroll_text_parses_direction_and_amount() {
        assert_eq!(parse_scroll_text("down:500").unwrap(), ("down", Some(500)));
        assert_eq!(parse_scroll_text("left:1").unwrap(), ("left", Some(1)));
    }

    #[test]
    fn scroll_text_rejects_bad_amount() {
        assert!(parse_scroll_text("down:abc").is_err());
        assert!(parse_scroll_text("down:0").is_err());
        assert!(parse_scroll_text("down:-5").is_err());
    }

    #[test]
    fn scroll_text_rejects_empty_direction() {
        assert!(parse_scroll_text("").is_err());
        assert!(parse_scroll_text(":500").is_err());
    }
}
