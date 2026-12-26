//! Validate only the bytes selected for this turn. Never resolve an external
//! attachment name as a filesystem path or pass a local filename to an agent.
use super::{wire::Attachment, Reason};
use base64::{engine::general_purpose::STANDARD, Engine};
use image::{ImageDecoder, ImageFormat, ImageReader, Limits};
use std::io::Cursor;

const MAX_BYTES: usize = 88 * 1024;
const MAX_PIXELS: u64 = 8_000_000;
const SIDE: u32 = 4096;

fn decode(item: &Attachment, remaining: &mut u64) -> Result<(), Reason> {
    let bytes = STANDARD.decode(&item.data).map_err(|_| Reason::Invalid)?;
    let format = match item.mime.as_str() {
        "image/png" if bytes.ends_with(b"\0\0\0\0IEND\xaeB`\x82") => ImageFormat::Png,
        "image/jpeg" if bytes.ends_with(&[0xff, 0xd9]) => ImageFormat::Jpeg,
        _ => return Err(Reason::Invalid),
    };
    let mut reader = ImageReader::with_format(Cursor::new(bytes), format);
    let mut limits = Limits::default();
    limits.max_image_width = Some(SIDE);
    limits.max_image_height = Some(SIDE);
    limits.max_alloc = Some(MAX_PIXELS * 8);
    reader.limits(limits);
    let decoder = reader.into_decoder().map_err(|_| Reason::Invalid)?;
    let (w, h) = decoder.dimensions();
    if w == 0 || h == 0 || w > SIDE || h > SIDE || decoder.total_bytes() > MAX_PIXELS * 8 {
        return Err(Reason::Invalid);
    }
    *remaining = remaining
        .checked_sub(u64::from(w) * u64::from(h))
        .ok_or(Reason::Invalid)?;
    // Decode one bounded raster at a time. Only the original encoded bytes are sent.
    let size = decoder.total_bytes() as usize;
    decoder
        .read_image(&mut vec![0; size])
        .map_err(|_| Reason::Invalid)
}

fn line(s: &str) -> Result<usize, Reason> {
    if !s.bytes().all(|b| b.is_ascii_digit()) {
        return Err(Reason::Invalid);
    }
    s.parse::<usize>()
        .ok()
        .filter(|n| *n > 0)
        .ok_or(Reason::Invalid)
}

pub(super) fn validate(
    items: &[Attachment],
    read: impl Fn(&str, Option<usize>, Option<usize>) -> Result<String, Reason>,
) -> Result<(), Reason> {
    if items.len() > 8
        || items
            .iter()
            .map(|i| i.name.len() + i.mime.len() + i.data.len())
            .sum::<usize>()
            > MAX_BYTES
    {
        return Err(Reason::Invalid);
    }
    let mut pixels = MAX_PIXELS;
    for item in items {
        if item.name.trim().is_empty()
            || item.name.len() > 256
            || item.name.contains(char::is_control)
            || item.data.is_empty()
            || item.data.contains('\0')
        {
            return Err(Reason::Invalid);
        }
        if let Some(reference) = item.name.strip_prefix('@') {
            if item.mime != "text/plain" {
                return Err(Reason::Invalid);
            }
            let (path, start, end) = match reference.split_once(':') {
                None => (reference, None, None),
                Some((path, range)) => match range.split_once('-') {
                    None => (path, Some(line(range)?), None),
                    Some((a, b)) => (path, Some(line(a)?), Some(line(b)?)),
                },
            };
            if read(path, start, end)? != item.data {
                return Err(Reason::ProjectChanged);
            }
        } else {
            if item.name.contains('\\')
                || item.name.split('/').any(|s| matches!(s, "" | "." | ".."))
            {
                return Err(Reason::Invalid);
            }
            if item.mime != "text/plain" {
                decode(item, &mut pixels)?;
            }
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn item(mime: &str, data: String) -> Attachment {
        Attachment {
            name: "a".into(),
            mime: mime.into(),
            data,
        }
    }
    fn check(items: &[Attachment]) -> Result<(), Reason> {
        validate(items, |_, _, _| panic!("no implicit filesystem access"))
    }
    #[test]
    fn bounded_names_counts_and_encoded_payload() {
        for n in [MAX_BYTES - 1, MAX_BYTES, MAX_BYTES + 1] {
            let a = item("text/plain", "x".repeat(n - 11));
            assert_eq!(check(&[a]).is_ok(), n <= MAX_BYTES);
        }
        let mut a = item("text/plain", "x".into());
        assert!(check(&vec![a.clone(); 8]).is_ok());
        assert!(check(&vec![a.clone(); 9]).is_err());
        for name in ["", "../file", "root//a", "a\nb", &"é".repeat(129)] {
            a.name = name.into();
            assert!(check(&[a.clone()]).is_err());
        }
        a.name = "folder/file.txt".into();
        assert!(check(&[a]).is_ok());
    }
    #[test]
    fn validate_actual_media_before_sending() {
        for (format, mime) in [
            (ImageFormat::Jpeg, "image/jpeg"),
            (ImageFormat::Png, "image/png"),
        ] {
            let mut bytes = Cursor::new(vec![]);
            image::DynamicImage::new_rgb8(2, 2)
                .write_to(&mut bytes, format)
                .unwrap();
            let valid = item(mime, STANDARD.encode(bytes.get_ref()));
            assert!(check(std::slice::from_ref(&valid)).is_ok());
            assert_eq!(decode(&valid, &mut 3), Err(Reason::Invalid));
            for malformed in [
                item(mime, "**".into()),
                item(mime, STANDARD.encode(&bytes.get_ref()[..10])),
                item("video/mp4", valid.data.clone()),
                item(
                    if format == ImageFormat::Png {
                        "image/jpeg"
                    } else {
                        "image/png"
                    },
                    valid.data,
                ),
            ] {
                assert_eq!(check(&[malformed]), Err(Reason::Invalid));
            }
        }
        let mut bytes = Cursor::new(vec![]);
        image::DynamicImage::new_rgb8(SIDE + 1, 1)
            .write_to(&mut bytes, ImageFormat::Png)
            .unwrap();
        assert_eq!(
            check(&[item("image/png", STANDARD.encode(bytes.into_inner()))]),
            Err(Reason::Invalid)
        );
    }
}
