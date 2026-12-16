use std::process::ExitCode;

mod auth;
use auth::{authenticate, valid_reason};

fn main() -> ExitCode {
    let args: Vec<_> = std::env::args().skip(1).collect();
    match args.as_slice() {
        [flag, reason] if flag == "--reason" && valid_reason(reason) => {
            ExitCode::from(authenticate(reason))
        }
        _ => {
            eprintln!("Expected --reason and one line of 1 to 300 printable characters.");
            ExitCode::from(64)
        }
    }
}
