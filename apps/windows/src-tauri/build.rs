fn main() {
    // Declaring the commands makes each one need a permission, granted to the connection page alone in
    // capabilities/connection.json, as OpenClaw does (apps/linux/src-tauri/build.rs).
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(
        tauri_build::AppManifest::new().commands(&[
            "connection",
            "resume",
            "test",
            "sign_in",
            "open_server",
            "sign_out",
            "remove_server",
            "check_for_updates",
            "download_update",
            "install_update",
        ]),
    ))
    .expect("Tauri build configuration should be valid");
}
