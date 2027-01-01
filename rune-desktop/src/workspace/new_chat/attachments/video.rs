use image::RgbaImage;
use rune::{Player, PlayerState, Thumbnails};
use rune_core::live::Wake;
use rune_media::video::Clock;
use std::{
    path::Path,
    sync::Arc,
    thread,
    time::{Duration, Instant},
};

const OPEN: &str =
    "This recording couldn’t be opened. Try a different format or attach screenshots.";
const TIME: &str = "Choose a time inside a recording up to 30 minutes long.";
const LIMIT: f64 = 1800.0;
const TIMEOUT: Duration = Duration::from_secs(12);

fn validate(length: f64, (width, height): (u32, u32)) -> Result<f64, &'static str> {
    if !length.is_finite()
        || length <= 0.0
        || length > LIMIT
        || !(1..=34_000_000).contains(&(u64::from(width) * u64::from(height)))
    {
        return Err("Choose a recording under 30 minutes, at a lower resolution.");
    }
    Ok(length)
}

// Called on the selection worker. Rune's paused preload reads the local file
// asynchronously. Pull the completed poster to publish its source metadata
// without starting playback or decoding a full-size headless frame.
pub(super) fn duration(path: &Path) -> Result<f64, &'static str> {
    #[cfg(windows)]
    if !matches!(path.components().next(), Some(std::path::Component::Prefix(prefix)) if matches!(prefix.kind(), std::path::Prefix::Disk(_)))
    {
        return Err(OPEN);
    }
    super::eligible(path)?;
    super::regular_limit(path, 256 * 1024 * 1024)
        .map_err(|_| "Choose a recording under 256 MB.")?;
    let player = Player::file(path);
    let wake = Wake::new(Arc::new(|| {}));
    let started = Instant::now();
    player.preload();
    while started.elapsed() < TIMEOUT {
        player
            .surface()
            .pull_video(Clock::Display(rune_core::time::now()), &wake);
        if matches!(player.state(), PlayerState::Failed(_)) {
            return Err(OPEN);
        }
        if let (Some(length), Some(size)) = (player.duration(), player.natural_size()) {
            return validate(length, size);
        }
        thread::sleep(Duration::from_millis(10));
    }
    Err(OPEN)
}

pub(super) fn frame(path: &Path, seconds: f64) -> Result<RgbaImage, &'static str> {
    if !(0.0..LIMIT).contains(&seconds) || seconds >= duration(path)? {
        return Err(TIME);
    }
    // Pass a Path, never a string that Rune could interpret as a remote URL.
    let batch = Thumbnails::request(path).at(seconds).max_size(1600).start();
    let started = Instant::now();
    while !batch.is_done() {
        if started.elapsed() >= TIMEOUT {
            batch.cancel();
            return Err(OPEN);
        }
        thread::sleep(Duration::from_millis(10));
    }
    let slot = batch.frame(0).filter(|slot| slot.is_ready()).ok_or(OPEN)?;
    let (width, height, pixels) = slot.pixels().to_rgba().ok_or(OPEN)?;
    if !(1..=1600).contains(&width) || !(1..=1600).contains(&height) {
        return Err(OPEN);
    }
    RgbaImage::from_raw(width, height, pixels).ok_or(OPEN)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bounds_duration_resolution_and_time() {
        for value in [0.0, -1.0, f64::NAN, f64::INFINITY, 1800.01] {
            assert!(validate(value, (640, 480)).is_err());
        }
        for size in [(0, 1), (1, 0), (8501, 4000), (u32::MAX, u32::MAX)] {
            assert!(validate(1.0, size).is_err());
        }
        assert_eq!(validate(1800.0, (8500, 4000)), Ok(1800.0));
        for seconds in [-0.01, f64::NAN, f64::INFINITY, 1800.0] {
            assert_eq!(frame(Path::new("missing.mp4"), seconds).unwrap_err(), TIME);
        }
    }

    #[test]
    #[ignore = "Run separately with RUNE_RGBW_VIDEO pointing to Rune's rgbw.mp4 fixture"]
    fn decodes_local_video_at_requested_time() {
        let path = std::path::PathBuf::from(std::env::var_os("RUNE_RGBW_VIDEO").unwrap());
        // The window host normally enables asynchronous media loads.
        rune_media::video::enable_playback();
        assert_eq!(duration(&path), Ok(1.0));
        assert_eq!(frame(&path, 1.0).unwrap_err(), TIME);
        for (seconds, channel) in [(0.0, 0), (0.3, 1), (0.6, 2)] {
            let image = frame(&path, seconds).unwrap();
            let pixel = image.get_pixel(image.width() / 2, image.height() / 2);
            assert!(
                pixel[channel] > 100
                    && pixel[(channel + 1) % 3] < 30
                    && pixel[(channel + 2) % 3] < 30,
                "{pixel:?}"
            );
        }
    }
}
