fn main() {
    tauri_build::try_build(
        tauri_build::Attributes::new().app_manifest(
            tauri_build::AppManifest::new().commands(&[
                "get_desktop_config",
                "save_desktop_config",
                "set_active_session",
                "get_notification_status",
                "send_test_notification",
                "open_settings_dialog",
                "open_main_window",
                "close_settings_window",
                "get_app_version",
                "get_update_status",
                "check_for_updates",
                "start_desktop_update",
                "skip_update_version",
                "dismiss_update_window",
                "open_update_dialog",
                "open_external_url",
                "open_release_page",
                "reload_main_window",
                "test_remote_connection",
            ]),
        ),
    )
    .expect("failed to run tauri-build");
}
