//! `#[tauri::command]` for shared source that Rune calls directly: the
//! function as it is written, with nothing generated around it.
use proc_macro::TokenStream;

#[proc_macro_attribute]
pub fn command(_: TokenStream, item: TokenStream) -> TokenStream {
    item
}
