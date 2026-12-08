//! The tray icon: update notice/action, open the window, the Connection window, check for
//! updates, quit (OpenClaw `apps/linux/src-tauri/src/tray.rs:21-23,168-183,227-258`).

use crate::updates::{UpdateErrorStage, UpdateStatus};
use tauri::menu::{MenuBuilder, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent};
use tauri::{App, AppHandle, Manager};

const UPDATE_NOTICE_ID: &str = "update-notice";
const OPEN_ID: &str = "open";
const CONNECTION_ID: &str = "connection";
const CHECK_UPDATES_ID: &str = "check-for-updates";
const QUIT_ID: &str = "quit";

pub struct TrayHandles {
    tray: TrayIcon<tauri::Wry>,
    update_notice: MenuItem<tauri::Wry>,
}

pub fn build(app: &App) -> tauri::Result<TrayHandles> {
    let update_notice =
        MenuItem::with_id(app, UPDATE_NOTICE_ID, "Up to date", false, None::<&str>)?;
    let menu = MenuBuilder::new(app)
        .item(&update_notice)
        .separator()
        .text(OPEN_ID, "Open Hypomnema")
        .text(CONNECTION_ID, "Connection…")
        .text(CHECK_UPDATES_ID, "Check for Updates…")
        .separator()
        .text(QUIT_ID, "Quit Hypomnema")
        .build()?;
    let tray = TrayIconBuilder::with_id("hypomnema")
        .icon(tauri::image::Image::from_bytes(include_bytes!(
            "../icons/32x32.png"
        ))?)
        .tooltip("Hypomnema")
        .menu(&menu)
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
            UPDATE_NOTICE_ID => handle_update_action(app),
            OPEN_ID => crate::show_main(app),
            CONNECTION_ID => crate::show_connection(app),
            CHECK_UPDATES_ID => crate::updates::spawn_check(app.clone(), true),
            QUIT_ID => app.exit(0),
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if matches!(
                event,
                TrayIconEvent::Click {
                    button: MouseButton::Left,
                    button_state: MouseButtonState::Up,
                    ..
                }
            ) {
                crate::show_main(tray.app_handle());
            }
        })
        .build(app)?;
    Ok(TrayHandles {
        tray,
        update_notice,
    })
}

fn handle_update_action(app: &AppHandle) {
    match app.state::<crate::updates::UpdateState>().status() {
        UpdateStatus::ReadyToInstall { .. } => {
            if let Err(error) = crate::updates::install(app) {
                eprintln!("Could not install update: {error}");
            }
        }
        UpdateStatus::Available { .. } => crate::show_about(app),
        _ => {}
    }
}

fn update_presentation(status: &UpdateStatus) -> (String, bool, String) {
    match status {
        UpdateStatus::Idle => ("Up to date".to_string(), false, "Hypomnema".to_string()),
        UpdateStatus::Checking { .. } => (
            "Checking for updates…".to_string(),
            false,
            "Hypomnema".to_string(),
        ),
        UpdateStatus::UpToDate { current, .. } => (
            format!("Hypomnema {current} is up to date"),
            false,
            "Hypomnema".to_string(),
        ),
        UpdateStatus::Available { version, .. } => (
            format!("Update to Hypomnema {version}…"),
            true,
            format!("Hypomnema — {version} available"),
        ),
        UpdateStatus::Downloading {
            version, percent, ..
        } => {
            let text = match percent {
                Some(pct) => format!("Downloading {version} ({pct}%)…"),
                None => format!("Downloading {version}…"),
            };
            (text, false, "Hypomnema".to_string())
        }
        UpdateStatus::ReadyToInstall { version, .. } => (
            format!("Install and Restart ({version})"),
            true,
            format!("Hypomnema — {version} ready to install"),
        ),
        UpdateStatus::Installing { version, .. } => (
            format!("Installing {version}…"),
            false,
            "Hypomnema".to_string(),
        ),
        UpdateStatus::Error { stage, .. } => {
            let label = match stage {
                UpdateErrorStage::Check => "Couldn't check for updates",
                UpdateErrorStage::Download => "Couldn't download update",
                UpdateErrorStage::Install => "Couldn't install update",
            };
            (label.to_string(), false, "Hypomnema".to_string())
        }
    }
}

pub fn refresh_update(app: &AppHandle, status: &UpdateStatus) {
    let (label, enabled, tooltip) = update_presentation(status);
    let handle = app.clone();
    if let Err(error) = app.run_on_main_thread(move || {
        if let Some(tray) = handle.try_state::<TrayHandles>() {
            let _ = tray.update_notice.set_text(label);
            let _ = tray.update_notice.set_enabled(enabled);
            let _ = tray.tray.set_tooltip(Some(tooltip));
        }
    }) {
        eprintln!("Could not refresh tray update notice: {error}");
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tray_error_labels_match_failure_stage() {
        assert_eq!(
            update_presentation(&UpdateStatus::error(UpdateErrorStage::Check, "offline")).0,
            "Couldn't check for updates"
        );
        assert_eq!(
            update_presentation(&UpdateStatus::error(UpdateErrorStage::Download, "timeout")).0,
            "Couldn't download update"
        );
        assert_eq!(
            update_presentation(&UpdateStatus::error(UpdateErrorStage::Install, "denied")).0,
            "Couldn't install update"
        );
    }
}
