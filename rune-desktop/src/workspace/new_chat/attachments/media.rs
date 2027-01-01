//! Decode and prepare on the selection worker. Review the same JPEG carried by the draft.
use super::*;
use base64::{Engine, engine::general_purpose::STANDARD};
use image::{
    DynamicImage, ImageDecoder, ImageFormat, ImageReader, codecs::jpeg::JpegEncoder,
    imageops::FilterType,
};
use std::io::Cursor;

pub(super) const IMAGE_LIMIT: u64 = 20 * 1024 * 1024;
const TOO_BIG: &str = "Select a smaller image or recording.";
const BAD: &str = "Couldn’t open this file. Try a PNG, JPEG or MP4.";
pub(super) fn image_type(path: &Path) -> Result<Option<ImageFormat>> {
    let ext = path
        .extension()
        .and_then(|s| s.to_str())
        .unwrap_or_default()
        .to_ascii_lowercase();
    match ext.as_str() {
        "jpeg" | "jpg" => Ok(Some(ImageFormat::Jpeg)),
        "png" => Ok(Some(ImageFormat::Png)),
        "webp" => Ok(Some(ImageFormat::WebP)),
        "gif" | "bmp" | "svg" | "ico" | "tif" | "tiff" | "heic" | "avif" => {
            Err("Choose a PNG, JPEG or WebP image.")
        }
        _ => Ok(None),
    }
}
pub(super) fn decode(data: Vec<u8>, format: ImageFormat, name: String) -> Result<Item> {
    let mut reader = ImageReader::with_format(Cursor::new(data), format);
    let mut limits = image::Limits::default();
    limits.max_alloc = Some(180 * 1024 * 1024);
    reader.limits(limits);
    let mut decoder = reader.into_decoder().map_err(|_| BAD)?;
    let (w, h) = decoder.dimensions();
    scale(w, h)?;
    if decoder.total_bytes() > 180 * 1024 * 1024 {
        return Err(TOO_BIG);
    }
    let orientation = decoder.orientation().map_err(|_| BAD)?;
    let mut image = DynamicImage::from_decoder(decoder).map_err(|_| BAD)?;
    image.apply_orientation(orientation);
    capture(image.into_rgba8(), name, 82000)
}
/// Shows an image that was already prepared.
pub(super) fn picture(data: &str) -> Option<rune::Pixels> {
    let bytes = STANDARD.decode(data).ok()?;
    let image = image::load_from_memory_with_format(&bytes, ImageFormat::Jpeg)
        .ok()?
        .into_rgba8();
    Some(rune::Pixels::from_rgba(
        image.width(),
        image.height(),
        image.into_raw(),
    ))
}
fn scale(w: u32, h: u32) -> Result<f64> {
    let area = u64::from(w) * u64::from(h);
    if !(1..=34_000_000).contains(&area) {
        return Err(TOO_BIG);
    }
    Ok(1f64
        .min(1600. / w.max(h) as f64)
        .min((1_000_000. / area as f64).sqrt()))
}
pub(super) fn capture(mut pixels: image::RgbaImage, name: String, budget: usize) -> Result<Item> {
    let (w, h) = pixels.dimensions();
    let mut factor = scale(w, h)?;
    for pixel in pixels.pixels_mut() {
        let a = u32::from(pixel[3]);
        for c in &mut pixel.0[..3] {
            *c = ((u32::from(*c) * a + 255 * (255 - a) + 127) / 255) as u8;
        }
        pixel[3] = 255;
    }
    let source = DynamicImage::ImageRgba8(pixels).into_rgb8();
    while factor > 0.015 {
        let dimension = |v: u32| (f64::from(v) * factor).round().max(1.) as u32;
        let smaller =
            image::imageops::resize(&source, dimension(w), dimension(h), FilterType::Triangle);
        let mut encoded = Vec::new();
        JpegEncoder::new_with_quality(&mut encoded, 86)
            .encode_image(&smaller)
            .map_err(|_| BAD)?;
        if encoded.len().div_ceil(3) * 4 <= budget {
            let data = STANDARD.encode(&encoded);
            let preview = image::load_from_memory_with_format(&encoded, ImageFormat::Jpeg)
                .map_err(|_| BAD)?
                .into_rgba8();
            let thumb =
                rune::Pixels::from_rgba(preview.width(), preview.height(), preview.into_raw());
            return Ok(Item {
                payload: LocalAttachment::prepare(name, "image/jpeg", data).ok_or(EXCLUDED)?,
                expanded: false,
                preview: Some(thumb),
            });
        }
        factor *= 0.75;
    }
    Err("Select a smaller image.")
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn jpeg_budget_white_background_and_dimensions_are_applied_together() {
        let im = image::RgbaImage::from_pixel(2000, 1000, image::Rgba([0, 0, 0, 0]));
        let item = capture(im, "image.png".into(), 82000).unwrap();
        assert_eq!(item.payload.mime(), "image/jpeg");
        assert!(item.payload.data().len() <= 82000);
        let jpeg = image::load_from_memory(&STANDARD.decode(item.payload.data()).unwrap())
            .unwrap()
            .into_rgb8();
        assert!(jpeg.width() <= 1600 && jpeg.width() * jpeg.height() <= 1_001_000);
        assert!(jpeg.get_pixel(0, 0).0.iter().all(|v| *v >= 254));
        let wire = serde_json::to_value(item).unwrap();
        assert_eq!(wire.as_object().unwrap().len(), 3);
        assert!(scale(10000, 3401).is_err());
        assert!(scale(0, 1).is_err());
    }
    #[test]
    fn media_previews_obey_the_receiving_hosts_filename_rules() {
        for name in ["a\\b.jpg", "../b.jpg", "bad//name.jpg", "@image.jpg"] {
            assert!(
                capture(image::RgbaImage::new(2, 2), name.to_owned(), 82000).is_err(),
                "{name}"
            );
        }
    }
    #[test]
    fn unsupported_and_renamed_payloads_do_not_become_text() {
        assert!(image_type(Path::new("animation.gif")).is_err());
        assert!(decode(b"hello".to_vec(), ImageFormat::Png, "renamed.png".into()).is_err());
    }
}
