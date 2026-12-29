//! Screen capture and downsampling.
//!
//! Primary path: `xcap` (CGWindow on macOS, X11/Wayland portal on Linux, DXGI on Windows).
//! macOS fallback: shell out to `screencapture -x` for environments where `xcap` regresses
//! (e.g. the CGDisplayCreateImageForRect removal on macOS 26+ that also broke nut-js).

use anyhow::{Context, Result, anyhow};
use fast_image_resize::{Resizer, images::Image as FirImage};
use image::{ImageEncoder, RgbaImage, codecs::png::PngEncoder};
use std::io::Cursor;

use crate::scaling::{LogicalRegion, region_in_frame, size_to_api_scale};

pub struct CaptureResult {
    /// Already downsampled to fit Claude's API limits, not yet encoded so that
    /// a caller can draw on it before the only encoding.
    pub image: RgbaImage,
    /// Dimensions AFTER downsampling (what gets reported as display_width_px / display_height_px).
    pub reported_width: u32,
    pub reported_height: u32,
    /// Logical screen dimensions BEFORE downsampling (used for coord scaling).
    pub logical_width: u32,
    pub logical_height: u32,
}

impl CaptureResult {
    fn new(source: RgbaImage, logical: (u32, u32), whole: bool) -> Result<Self> {
        // Clicks are mapped from the size of the display, so a whole display is
        // always shown at the size that mapping assumes, whatever its density.
        let size = if whole { logical } else { source.dimensions() };
        let image = downsample(source, size)?;
        Ok(Self { reported_width: image.width(), reported_height: image.height(), image, logical_width: logical.0, logical_height: logical.1 })
    }
    pub fn png(&self) -> Result<Vec<u8>> {
        encode_png(&self.image)
    }
}

/// Capture the primary display and optionally crop to `region` (in logical
/// screen pixels) before downsampling. The PNG is downsampled to fit API limits.
///
/// `reported_*` dimensions reflect the post-downsample output size.
/// `logical_*` dimensions reflect the full display size (not the cropped
/// region) — callers need the full logical extents to map cursor / click
/// coordinates back to API space via [`crate::scaling::api_to_logical`].
pub fn capture_primary_display_region(region: Option<LogicalRegion>) -> Result<CaptureResult> {
    #[cfg(target_os="macos")]
    if crate::live_macos::ScreenStream::supported(){
        return capture_display_region(primary_or_first_monitor()?,region);
    }
    #[cfg(target_os = "macos")]
    require_screen_recording_permission()?;

    let image = try_xcap(region)
        .or_else(|e| {
            tracing::warn!("xcap capture failed: {e}, trying fallback");
            #[cfg(target_os = "macos")]
            if is_permission_error(&e) {
                return Err(screen_recording_hint());
            }
            try_fallback(region)
        })
        .map_err(|e| {
            #[cfg(target_os = "macos")]
            if is_permission_error(&e) {
                return screen_recording_hint();
            }
            e
        })?;
    Ok(image)
}

/// Capture an explicitly selected display. Never fall back to the primary
/// display when an ID has gone stale: that could expose a different screen.
pub fn capture_display_region(monitor: xcap::Monitor, region: Option<LogicalRegion>) -> Result<CaptureResult> {
    #[cfg(target_os = "macos")]
    require_screen_recording_permission()?;
    let rgba = capture_display_frame_rgba(&monitor)?;
    let (logical_width, logical_height) = logical_size(&monitor, &rgba);
    let cropped = match region { None => rgba, Some(value) => crop_rgba(&rgba, value, (logical_width, logical_height))? };
    CaptureResult::new(cropped, (logical_width, logical_height), region.is_none())
}

pub struct WindowPicture {
    pub png: Vec<u8>,
    pub width: u32,
    pub height: u32,
    /// Size of the window in the points that window coordinates use.
    pub points: (u32, u32),
}

/// Picture of one window only. It also works while other windows cover it.
pub fn window_picture(window_id: u32, pid: Option<u32>) -> Result<WindowPicture> {
    #[cfg(target_os = "macos")]
    require_screen_recording_permission()?;
    let window = xcap::Window::all().context("list desktop windows")?.into_iter()
        .find(|window| window.id().ok() == Some(window_id) && pid.map_or(true, |pid| window.pid().ok() == Some(pid)))
        .ok_or_else(|| anyhow!("window target is stale or unavailable; list windows again"))?;
    let (png, width, height) = downsample_and_encode(window.capture_image().context("capture selected window")?)?;
    Ok(WindowPicture { png, width, height, points: (window.width().unwrap_or(0), window.height().unwrap_or(0)) })
}

/// Raw exact-display frame, without a primary-display fallback.
pub fn capture_display_frame_rgba(monitor:&xcap::Monitor)->Result<RgbaImage>{
    #[cfg(target_os="macos")]
    {
        require_screen_recording_permission()?;
        if crate::live_macos::ScreenStream::supported(){
            return crate::live_macos::ScreenStream::start(monitor.id()?,monitor.width()?,monitor.height()?,30)?.frame();
        }
    }
    monitor.capture_image().context("capture selected display")
}

pub fn monitor_by_id(display_id: u32) -> Result<xcap::Monitor> {
    xcap::Monitor::all().context("list desktop displays")?.into_iter()
        .find(|monitor| monitor.id().ok() == Some(display_id))
        .ok_or_else(|| anyhow!("display target is stale or unavailable; list displays again"))
}

/// Capture the primary display into a raw RGBA image, cropped to `region` if
/// given. Used by the recording pipeline (which needs raw frames, not PNGs).
///
/// Returns the image together with the full logical display dimensions, so
/// the caller can translate subsequent ROIs / coordinates relative to the
/// same baseline.
pub fn capture_primary_frame_rgba(
    region: Option<LogicalRegion>,
) -> Result<(RgbaImage, u32, u32)> {
    #[cfg(target_os = "macos")]
    require_screen_recording_permission()?;

    let primary = primary_or_first_monitor()?;
    let rgba: RgbaImage = match primary.capture_image() {
        Ok(img) => img,
        Err(e) => {
            #[cfg(target_os = "macos")]
            {
                let err = anyhow!(e.to_string());
                if is_permission_error(&err) {
                    return Err(screen_recording_hint());
                }
                return Err(err.context("xcap capture_image failed"));
            }
            #[cfg(not(target_os = "macos"))]
            return Err(anyhow!(e).context("xcap capture_image failed"));
        }
    };
    let (logical_w, logical_h) = logical_size(&primary, &rgba);
    let cropped = match region {
        None => rgba,
        Some(r) => crop_rgba(&rgba, r, (logical_w, logical_h))?,
    };
    Ok((cropped, logical_w, logical_h))
}

/// Size of the display in the coordinates that regions and clicks use. A frame
/// may hold more pixels than that on a high-density display.
fn logical_size(monitor: &xcap::Monitor, frame: &RgbaImage) -> (u32, u32) {
    match (monitor.width(), monitor.height()) {
        (Ok(width), Ok(height)) if width > 0 && height > 0 => (width, height),
        _ => frame.dimensions(),
    }
}

/// Crop an RGBA frame of a display to a region given in display coordinates.
/// Returns an error if the region extends beyond the source image bounds.
fn crop_rgba(src: &RgbaImage, region: LogicalRegion, logical: (u32, u32)) -> Result<RgbaImage> {
    let r = region_in_frame(region, logical, src.dimensions());
    if r.x + r.w > src.width() || r.y + r.h > src.height() {
        return Err(anyhow!(
            "region [{},{},{},{}] exceeds image bounds {}x{}",
            r.x,
            r.y,
            r.w,
            r.h,
            src.width(),
            src.height(),
        ));
    }
    Ok(image::imageops::crop_imm(src, r.x, r.y, r.w, r.h).to_image())
}

/// Pick the primary monitor if one is flagged, otherwise the first.
///
/// Headless Linux setups (Xvfb, Xtigervnc, VNC-in-a-container) regularly
/// return monitors with `is_primary() == false` for every output. Before
/// this helper, both capture and coordinate scaling would hard-fail with
/// "no primary monitor found" on every Linux agent VPS we shipped to.
/// Falling back to the first monitor is correct for single-display setups
/// (which VPSs always are) and still prefers a real primary flag when the
/// display server sets one (Xorg-on-a-real-machine).
pub fn primary_or_first_monitor() -> Result<xcap::Monitor> {
    let monitors = xcap::Monitor::all().context("xcap::Monitor::all failed")?;
    if monitors.is_empty() {
        return Err(anyhow!("no monitors detected"));
    }
    if let Some(m) = monitors.iter().find(|m| m.is_primary().unwrap_or(false)) {
        return Ok(m.clone());
    }
    tracing::warn!(
        "no primary monitor flagged (common on Xvfb/VNC/headless X); falling back to first of {} monitors",
        monitors.len(),
    );
    Ok(monitors.into_iter().next().expect("non-empty checked above"))
}

fn try_xcap(region: Option<LogicalRegion>) -> Result<CaptureResult> {
    let primary = primary_or_first_monitor()?;
    let rgba: RgbaImage = primary.capture_image().context("xcap capture_image failed")?;
    let (logical_w, logical_h) = logical_size(&primary, &rgba);
    let cropped = match region {
        None => rgba,
        Some(r) => crop_rgba(&rgba, r, (logical_w, logical_h))?,
    };
    CaptureResult::new(cropped, (logical_w, logical_h), region.is_none())
}

#[cfg(target_os = "macos")]
fn try_fallback(region: Option<LogicalRegion>) -> Result<CaptureResult> {
    use std::process::Command;
    let tmp = std::env::temp_dir().join(format!(
        "openagent-computer-control-{}.png",
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)?
            .as_nanos()
    ));
    let status = Command::new("screencapture")
        .args(["-x", tmp.to_str().ok_or_else(|| anyhow!("non-utf8 tmp path"))?])
        .status()
        .context("spawn screencapture")?;
    if !status.success() {
        let _ = std::fs::remove_file(&tmp);
        return Err(anyhow!("screencapture exited with {status}"));
    }
    let bytes = std::fs::read(&tmp);
    let _ = std::fs::remove_file(&tmp);
    let bytes = bytes.context("read screencapture png")?;
    let img = image::load_from_memory(&bytes)?.to_rgba8();
    let (logical_w, logical_h) = match primary_or_first_monitor() {
        Ok(monitor) => logical_size(&monitor, &img),
        Err(_) => img.dimensions(),
    };
    let cropped = match region {
        None => img,
        Some(r) => crop_rgba(&img, r, (logical_w, logical_h))?,
    };
    CaptureResult::new(cropped, (logical_w, logical_h), region.is_none())
}

#[cfg(not(target_os = "macos"))]
fn try_fallback(_region: Option<LogicalRegion>) -> Result<CaptureResult> {
    Err(anyhow!("no fallback available on this platform"))
}

/// Downsample and encode. Returns (png_bytes, width, height) in downsampled space.
pub fn downsample_and_encode(src: RgbaImage) -> Result<(Vec<u8>, u32, u32)> {
    let size = src.dimensions();
    let image = downsample(src, size)?;
    Ok((encode_png(&image)?, image.width(), image.height()))
}

fn encode_png(image: &RgbaImage) -> Result<Vec<u8>> {
    let mut buf = Cursor::new(Vec::with_capacity((image.width() * image.height() * 2) as usize));
    PngEncoder::new(&mut buf)
        .write_image(image.as_raw(), image.width(), image.height(), image::ExtendedColorType::Rgba8)?;
    Ok(buf.into_inner())
}

/// Resize to what API limits allow for a picture of `size`, using Lanczos3.
fn downsample(src: RgbaImage, size: (u32, u32)) -> Result<RgbaImage> {
    let (w, h) = (src.width(), src.height());
    let scale = size_to_api_scale(size.0, size.1);
    let fit = |value: u32| if (scale - 1.0).abs() < f64::EPSILON { value } else { ((value as f64 * scale).floor() as u32).max(1) };
    let (new_w, new_h) = (fit(size.0), fit(size.1));
    if (new_w, new_h) == (w, h) {
        Ok(src)
    } else {
        // from_vec_u8(width, height, buffer, pixel_type) -> Result<Self, ImageBufferError>
        let src_view = FirImage::from_vec_u8(
            w,
            h,
            src.into_raw(),
            fast_image_resize::PixelType::U8x4,
        )
        .map_err(|e| anyhow!("FirImage::from_vec_u8 failed: {e}"))?;
        let mut dst = FirImage::new(new_w, new_h, fast_image_resize::PixelType::U8x4);
        let mut resizer = Resizer::new();
        resizer
            .resize(&src_view, &mut dst, None)
            .map_err(|e| anyhow!("resize failed: {e}"))?;
        RgbaImage::from_raw(new_w, new_h, dst.into_vec())
            .ok_or_else(|| anyhow!("resize returned invalid buffer"))
    }
}

/// Draw a 20-pixel-half-width red crosshair centered at (cx, cy) in the image,
/// 3 pixels thick. Ports the loop at computer.ts:376-401.
pub fn draw_crosshair(img: &mut RgbaImage, cx: i32, cy: i32) {
    const SIZE: i32 = 20;
    const COLOR: image::Rgba<u8> = image::Rgba([255, 0, 0, 255]);
    let (w, h) = (img.width() as i32, img.height() as i32);
    // Horizontal (3 rows thick for visibility)
    for x in (cx - SIZE).max(0)..=(cx + SIZE).min(w - 1) {
        for dy in [-1, 0, 1] {
            let y = cy + dy;
            if y >= 0 && y < h {
                img.put_pixel(x as u32, y as u32, COLOR);
            }
        }
    }
    // Vertical (3 columns thick)
    for y in (cy - SIZE).max(0)..=(cy + SIZE).min(h - 1) {
        for dx in [-1, 0, 1] {
            let x = cx + dx;
            if x >= 0 && x < w {
                img.put_pixel(x as u32, y as u32, COLOR);
            }
        }
    }
}

#[cfg(target_os = "macos")]
fn is_permission_error(e: &anyhow::Error) -> bool {
    let s = format!("{e:#}").to_lowercase();
    s.contains("screen recording")
        || s.contains("not authorized")
        || s.contains("cgrequestscreencaptureaccess")
        || s.contains("kcgerror")
}

// xcap/CGWindow can return a syntactically valid black frame when macOS has
// denied Screen Recording. Treating that as success is both misleading and a
// permission-boundary bug: callers must never infer that pixels were captured
// when TCC withheld them. Use Apple's explicit preflight before every capture.
// The request call registers the stable signed helper with System Settings and
// presents the native prompt when appropriate; this process still fails closed
// until the user grants access and restarts it.
#[cfg(target_os = "macos")]
#[link(name = "CoreGraphics", kind = "framework")]
extern "C" {
    fn CGPreflightScreenCaptureAccess() -> bool;
    fn CGRequestScreenCaptureAccess() -> bool;
}

#[cfg(target_os = "macos")]
pub(crate) fn require_screen_recording_permission() -> Result<()> {
    // SAFETY: both zero-argument CoreGraphics functions are process-wide TCC
    // queries available on every supported macOS version (10.15+).
    if unsafe { CGPreflightScreenCaptureAccess() } {
        return Ok(());
    }
    let _ = unsafe { CGRequestScreenCaptureAccess() };
    Err(screen_recording_hint())
}

#[cfg(target_os = "macos")]
fn screen_recording_hint() -> anyhow::Error {
    anyhow!(crate::permission::hint(crate::permission::Grant::ScreenRecording))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn downsample_large_image_shrinks_to_limit() {
        let src = RgbaImage::from_pixel(3840, 2160, image::Rgba([10, 20, 30, 255]));
        let (bytes, w, h) = downsample_and_encode(src).unwrap();
        assert!(w.max(h) <= crate::scaling::MAX_LONG_EDGE);
        assert!((w as u64 * h as u64) as f64 <= crate::scaling::MAX_PIXELS * 1.01);
        assert_eq!(&bytes[..8], b"\x89PNG\r\n\x1a\n");
    }

    #[test]
    fn downsample_small_image_unchanged() {
        let src = RgbaImage::from_pixel(800, 600, image::Rgba([1, 2, 3, 255]));
        let (_, w, h) = downsample_and_encode(src).unwrap();
        assert_eq!((w, h), (800, 600));
    }

    #[test]
    fn a_region_selects_the_same_area_on_a_high_density_frame() {
        // 200x100 display captured at two pixels per point; right half is red.
        let mut frame = RgbaImage::from_pixel(400, 200, image::Rgba([0, 0, 0, 255]));
        for (x, _, pixel) in frame.enumerate_pixels_mut() {
            if x >= 200 { *pixel = image::Rgba([255, 0, 0, 255]); }
        }
        let region = LogicalRegion { x: 100, y: 0, w: 100, h: 100 };
        let crop = crop_rgba(&frame, region, (200, 100)).unwrap();
        assert_eq!(crop.dimensions(), (200, 200));
        assert!(crop.pixels().all(|pixel| pixel.0[0] == 255));
        assert!(crop_rgba(&frame, LogicalRegion { x: 150, y: 0, w: 100, h: 10 }, (200, 100)).is_err());
    }

    #[test]
    fn a_small_high_density_display_is_shown_at_the_size_clicks_assume() {
        // 1280x800 points fit the limits, their 2560x1600 pixels do not.
        let frame = RgbaImage::from_pixel(2560, 1600, image::Rgba([0, 0, 0, 255]));
        let result = CaptureResult::new(frame, (1280, 800), true).unwrap();
        assert_eq!((result.reported_width, result.reported_height), (1280, 800));
        assert_eq!(crate::scaling::api_to_logical(640, 400, 1280, 800), (640, 400));
        assert_eq!(&result.png().unwrap()[..8], b"\x89PNG\r\n\x1a\n");
    }

    #[test]
    fn crosshair_paints_red_at_center() {
        let mut img = RgbaImage::from_pixel(100, 100, image::Rgba([0, 0, 0, 255]));
        draw_crosshair(&mut img, 50, 50);
        assert_eq!(*img.get_pixel(50, 50), image::Rgba([255, 0, 0, 255]));
        assert_eq!(*img.get_pixel(60, 50), image::Rgba([255, 0, 0, 255]));
        assert_eq!(*img.get_pixel(50, 60), image::Rgba([255, 0, 0, 255]));
        assert_eq!(*img.get_pixel(99, 99), image::Rgba([0, 0, 0, 255]));
    }

    #[test]
    fn crosshair_near_edge_does_not_panic() {
        let mut img = RgbaImage::from_pixel(50, 50, image::Rgba([0, 0, 0, 255]));
        draw_crosshair(&mut img, 0, 0);
        draw_crosshair(&mut img, 49, 49);
        draw_crosshair(&mut img, -5, 100);
    }

    #[test]
    #[ignore] // run with `cargo test capture_real -- --ignored --nocapture`
    fn capture_real_display() {
        let r = capture_primary_display_region(None).unwrap();
        std::fs::write("/tmp/smoke.png", r.png().unwrap()).unwrap();
        println!("logical: {}x{}", r.logical_width, r.logical_height);
        println!("reported: {}x{}", r.reported_width, r.reported_height);
    }
}
