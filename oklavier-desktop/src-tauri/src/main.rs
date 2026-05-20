// Prevents an extra console window from spawning on Windows in release builds.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

fn main() {
    oklavier_desktop_lib::run()
}
