//! The changed lines of one file, with two lines around each change.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Side {
    Before,
    After,
    Context,
}
#[derive(Clone, Debug, PartialEq)]
pub(super) struct Line<'a> {
    pub side: Side,
    pub number: usize,
    pub text: &'a str,
    /// Unchanged lines were left out above this one.
    pub gap: bool,
}

/// Beyond this the changed middle is shown as one replacement.
const CELLS: usize = 262_144;

/// Also says whether the middle was too large to compare line by line.
pub(super) fn compare<'a>(before: &'a str, after: &'a str) -> (Vec<Line<'a>>, bool) {
    let a: Vec<&str> = before.split_inclusive('\n').collect();
    let b: Vec<&str> = after.split_inclusive('\n').collect();
    let start = a.iter().zip(&b).take_while(|(x, y)| x == y).count();
    let end = a[start..]
        .iter()
        .rev()
        .zip(b[start..].iter().rev())
        .take_while(|(x, y)| x == y)
        .count();
    let (end_a, end_b) = (a.len() - end, b.len() - end);
    let width = end_b - start + 1;
    let size = (end_a - start + 1) * width;
    let coarse = size > CELLS;
    let mut matrix = vec![0u32; if coarse { 0 } else { size }];
    let at = |i: usize, j: usize| (i - start) * width + j - start;
    if !coarse {
        for i in (start..end_a).rev() {
            for j in (start..end_b).rev() {
                matrix[at(i, j)] = if a[i] == b[j] {
                    1 + matrix[at(i + 1, j + 1)]
                } else {
                    matrix[at(i + 1, j)].max(matrix[at(i, j + 1)])
                };
            }
        }
    }
    let mut all = Vec::new();
    let line = |side, number, text| Line {
        side,
        number,
        text,
        gap: false,
    };
    for (k, text) in b
        .iter()
        .enumerate()
        .take(start)
        .skip(start.saturating_sub(2))
    {
        all.push(line(Side::Context, k + 1, *text));
    }
    let (mut i, mut j) = (start, start);
    while i < end_a || j < end_b {
        if !coarse && i < end_a && j < end_b && a[i] == b[j] {
            all.push(line(Side::Context, j + 1, b[j]));
            i += 1;
            j += 1;
        } else if i < end_a
            && (coarse || j == end_b || matrix[at(i + 1, j)] >= matrix[at(i, j + 1)])
        {
            all.push(line(Side::Before, i + 1, a[i]));
            i += 1;
        } else {
            all.push(line(Side::After, j + 1, b[j]));
            j += 1;
        }
    }
    for (k, text) in b.iter().enumerate().skip(j).take(2) {
        all.push(line(Side::Context, k + 1, *text));
    }
    let near: Vec<bool> = (0..all.len())
        .map(|k| {
            let around = &all[k.saturating_sub(2)..(k + 3).min(all.len())];
            around.iter().any(|l| l.side != Side::Context)
        })
        .collect();
    let mut gap = start > 2;
    let mut rows = Vec::new();
    for (line, near) in all.into_iter().zip(near) {
        if near {
            rows.push(Line { gap, ..line });
        }
        gap = !near;
    }
    (rows, coarse)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn shape<'a>(rows: &[Line<'a>]) -> Vec<(Side, usize, &'a str, bool)> {
        rows.iter()
            .map(|l| (l.side, l.number, l.text, l.gap))
            .collect()
    }

    #[test]
    fn keeps_two_lines_around_each_change_and_marks_what_was_left_out() {
        let before = "1\n2\n3\n4\n5\n6\n7\n8\n9\n";
        let after = "1\n2\n3\nfour\n5\n6\n7\n8\nnine\n";
        let (rows, coarse) = compare(before, after);
        assert!(!coarse);
        use Side::*;
        assert_eq!(
            shape(&rows),
            [
                (Context, 2, "2\n", true),
                (Context, 3, "3\n", false),
                (Before, 4, "4\n", false),
                (After, 4, "four\n", false),
                (Context, 5, "5\n", false),
                (Context, 6, "6\n", false),
                (Context, 7, "7\n", false),
                (Context, 8, "8\n", false),
                (Before, 9, "9\n", false),
                (After, 9, "nine\n", false),
            ]
        );
    }

    #[test]
    fn created_deleted_and_unfinished_files_lose_no_line() {
        use Side::*;
        assert_eq!(
            shape(&compare("", "a\nb").0),
            [(After, 1, "a\n", false), (After, 2, "b", false)]
        );
        assert_eq!(shape(&compare("a\n", "").0), [(Before, 1, "a\n", false)]);
        // Only the final newline differs.
        assert_eq!(
            shape(&compare("a", "a\n").0),
            [(Before, 1, "a", false), (After, 1, "a\n", false)]
        );
        assert!(compare("same\n", "same\n").0.is_empty());
    }

    #[test]
    fn a_very_large_change_is_one_replacement() {
        let many = |word: &str| (0..600).map(|i| format!("{word}{i}\n")).collect::<String>();
        let (before, after) = (many("a"), many("b"));
        let (rows, coarse) = compare(&before, &after);
        assert!(coarse);
        assert_eq!(rows.len(), 1200);
        assert!(rows[..600].iter().all(|l| l.side == Side::Before));
    }
}
