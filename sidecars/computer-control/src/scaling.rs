//! Coordinate and image scaling to match Claude's image autoscaling behavior.
//! Claude downsamples images larger than 1568px on the long edge or 1.15MP.
//! We pre-scale so the reported dimensions match what Claude actually sees.

pub const MAX_LONG_EDGE: u32 = 1568;
pub const MAX_PIXELS: f64 = 1.15 * 1024.0 * 1024.0;

/// Scale factor to shrink a (width, height) image to fit API limits. Always `<= 1.0`.
pub fn size_to_api_scale(width: u32, height: u32) -> f64 {
    let long_edge = width.max(height) as f64;
    let total_pixels = (width as u64 * height as u64) as f64;

    let long_edge_scale = if long_edge > MAX_LONG_EDGE as f64 {
        MAX_LONG_EDGE as f64 / long_edge
    } else {
        1.0
    };
    let pixel_scale = if total_pixels > MAX_PIXELS {
        (MAX_PIXELS / total_pixels).sqrt()
    } else {
        1.0
    };
    long_edge_scale.min(pixel_scale)
}

/// Inverse scale: API image coordinates → logical screen coordinates.
pub fn api_to_logical_scale(logical_width: u32, logical_height: u32) -> f64 {
    let api_scale = size_to_api_scale(logical_width, logical_height);
    1.0 / api_scale
}

/// Convert an (x, y) from API image coords to logical screen coords.
pub fn api_to_logical(x: i32, y: i32, logical_w: u32, logical_h: u32) -> (i32, i32) {
    let s = api_to_logical_scale(logical_w, logical_h);
    ((x as f64 * s).round() as i32, (y as f64 * s).round() as i32)
}

/// Map image-relative coordinates onto a selected display in global desktop
/// space. The origin may be negative when a display sits left or above another.
pub fn api_to_display_global(
    x: i32, y: i32, width: u32, height: u32, origin_x: i32, origin_y: i32,
) -> Result<(i32, i32), String> {
    let (local_x, local_y) = api_to_logical(x, y, width, height);
    if local_x < 0 || local_y < 0 || local_x as u32 >= width || local_y as u32 >= height {
        return Err(format!("Coordinates ({local_x}, {local_y}) are outside display bounds of {width}x{height}"));
    }
    Ok((origin_x.checked_add(local_x).ok_or("display x coordinate overflow")?,
        origin_y.checked_add(local_y).ok_or("display y coordinate overflow")?))
}

/// A cropping rectangle in logical screen pixels. Used for both screenshot
/// and screen-recording ROI. Produced by [`api_region_to_logical`].
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LogicalRegion {
    pub x: u32,
    pub y: u32,
    pub w: u32,
    pub h: u32,
}

/// Convert an `(x, y, w, h)` ROI from API image coords to logical screen coords,
/// clamping to `[0, logical_w) x [0, logical_h)`. Returns `Err` if the region
/// has zero area after clamping or if any dimension is negative.
///
/// ROI is expressed in API image space (the same space Claude sees and clicks in)
/// to match the existing `coordinate` convention in [`super::tool::ComputerArgs`].
pub fn api_region_to_logical(
    region: [i32; 4],
    logical_w: u32,
    logical_h: u32,
) -> Result<LogicalRegion, String> {
    let [ax, ay, aw, ah] = region;
    if aw <= 0 || ah <= 0 {
        return Err(format!(
            "region width and height must be positive, got [{ax},{ay},{aw},{ah}]"
        ));
    }
    let s = api_to_logical_scale(logical_w, logical_h);
    let lx = (ax as f64 * s).round() as i32;
    let ly = (ay as f64 * s).round() as i32;
    let lw = (aw as f64 * s).round() as i32;
    let lh = (ah as f64 * s).round() as i32;

    let x0 = lx.max(0) as u32;
    let y0 = ly.max(0) as u32;
    let x1 = (lx + lw).min(logical_w as i32).max(0) as u32;
    let y1 = (ly + lh).min(logical_h as i32).max(0) as u32;

    if x1 <= x0 || y1 <= y0 {
        return Err(format!(
            "region [{ax},{ay},{aw},{ah}] falls outside display bounds {logical_w}x{logical_h}"
        ));
    }
    Ok(LogicalRegion {
        x: x0,
        y: y0,
        w: x1 - x0,
        h: y1 - y0,
    })
}

/// Translate a region from display coordinates to the pixels of a captured frame.
pub fn region_in_frame(region: LogicalRegion, logical: (u32, u32), frame: (u32, u32)) -> LogicalRegion {
    if logical == frame || logical.0 == 0 || logical.1 == 0 {
        return region;
    }
    let sx = frame.0 as f64 / logical.0 as f64;
    let sy = frame.1 as f64 / logical.1 as f64;
    let edge = |value: u32, scale: f64| (value as f64 * scale).round() as u32;
    let (x, y) = (edge(region.x, sx), edge(region.y, sy));
    LogicalRegion {
        x,
        y,
        w: edge(region.x + region.w, sx).saturating_sub(x).max(1),
        h: edge(region.y + region.h, sy).saturating_sub(y).max(1),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn regions_scale_with_the_frame_density() {
        let region = LogicalRegion { x: 10, y: 20, w: 30, h: 40 };
        assert_eq!(region_in_frame(region, (100, 100), (100, 100)), region);
        assert_eq!(region_in_frame(region, (100, 100), (200, 200)), LogicalRegion { x: 20, y: 40, w: 60, h: 80 });
        assert_eq!(region_in_frame(region, (100, 100), (150, 150)), LogicalRegion { x: 15, y: 30, w: 45, h: 60 });
    }

    #[test]
    fn small_image_no_scaling() {
        assert_eq!(size_to_api_scale(800, 600), 1.0);
    }

    #[test]
    fn long_edge_scales_down() {
        // Note: the plan's original case used 3840x2160, but pixel-count binds there
        // (pixel scale ≈ 0.381 < long-edge scale ≈ 0.408). 2000x400 has 800k pixels
        // well under MAX_PIXELS, so only the long-edge constraint fires here.
        // 2000x400: long edge 2000 > 1568, but total pixels 800_000 < MAX_PIXELS,
        // so only the long-edge constraint fires → scale = 1568 / 2000.
        let s = size_to_api_scale(2000, 400);
        assert!((s - 1568.0 / 2000.0).abs() < 1e-9);
    }

    #[test]
    fn pixel_count_scales_down() {
        // 1200x1100 = 1_320_000 pixels > 1.15MP (1_205_534). Long edge 1200 < 1568.
        let s = size_to_api_scale(1200, 1100);
        assert!(s < 1.0);
        assert!(s > 0.9);
        let expected = (MAX_PIXELS / (1200.0 * 1100.0)).sqrt();
        assert!((s - expected).abs() < 1e-9);
    }

    #[test]
    fn api_to_logical_applies_inverse_scale() {
        // Claude sends a coord in downsampled space; we scale up to logical.
        // For a 3840x2560 display, pixel-count constraint binds (≈ 0.35023), inverse ≈ 2.8553.
        // (100 * 2.8553).round() = 286.
        let (lx, ly) = api_to_logical(100, 100, 3840, 2560);
        assert_eq!((lx, ly), (286, 286));
    }

    #[test]
    fn explicit_display_coordinates_use_its_origin_and_reject_outside() {
        assert_eq!(api_to_display_global(10, 20, 800, 600, -800, 100).unwrap(), (-790, 120));
        assert!(api_to_display_global(800, 20, 800, 600, -800, 100).is_err());
    }

    #[test]
    fn api_region_to_logical_clamps_and_scales() {
        // 3840x2560 display → api_to_logical scale ≈ 2.8553 (pixel-count constraint).
        // ROI [100, 100, 200, 200] in API space → logical [286, 286, 571, 571].
        let r = api_region_to_logical([100, 100, 200, 200], 3840, 2560).unwrap();
        assert_eq!((r.x, r.y), (286, 286));
        assert_eq!((r.w, r.h), (571, 571));
    }

    #[test]
    fn api_region_to_logical_rejects_out_of_bounds() {
        assert!(api_region_to_logical([100_000, 100_000, 10, 10], 1920, 1080).is_err());
        assert!(api_region_to_logical([-10, -10, 5, 5], 1920, 1080).is_err());
        assert!(api_region_to_logical([0, 0, 0, 10], 1920, 1080).is_err());
        assert!(api_region_to_logical([0, 0, 10, -5], 1920, 1080).is_err());
    }

    #[test]
    fn api_region_to_logical_clamps_partial_overlap() {
        // On a display small enough that API == logical (no downsample), a
        // region running past the right edge is clamped to the display width
        // rather than being rejected outright. Picks 800x600 so size_to_api_scale
        // is exactly 1.0 and coordinate arithmetic is trivial to verify.
        let r = api_region_to_logical([700, 400, 200, 100], 800, 600).unwrap();
        assert_eq!(r.x, 700);
        assert_eq!(r.x + r.w, 800);
        assert_eq!(r.y + r.h, 500);
    }

    #[test]
    fn common_display_sizes_produce_valid_scales() {
        for (w, h) in [(1920, 1080), (2560, 1440), (3840, 2160), (3840, 2560), (1344, 896)] {
            let s = size_to_api_scale(w, h);
            assert!(s > 0.0 && s <= 1.0, "bad scale {s} for {w}x{h}");
        }
    }
}
