//! The tray icon: the Node's state and its actions first, then the update notice/action, then open the window, the
//! Connection window, check for updates, and quit (OpenClaw
//! `apps/linux/src-tauri/src/tray.rs:21-23,84-89,168-183,227-258`; cut to what the Mac app's menu bar shows, issue
//! #2363). The menu is rebuilt when either the Node's rows or the update status changes, since a Tauri menu item
//! cannot be hidden.

use crate::node_state::Row;
use crate::updates::{UpdateErrorStage, UpdateStatus};
use std::sync::Mutex;
use tauri::menu::{Menu, MenuBuilder, MenuItemBuilder};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{App, AppHandle, Manager, Wry};

const TRAY_ID: &str = "hypomnema";
const UPDATE_NOTICE_ID: &str = "update-notice";
const OPEN_ID: &str = "open";
const CONNECTION_ID: &str = "connection";
const CHECK_UPDATES_ID: &str = "check-for-updates";
pub const QUIT_ID: &str = "quit";

struct TrayState {
    rows: Vec<Row>,
    update: UpdateStatus,
}

pub struct TrayHandles(Mutex<TrayState>);

/// An action's title with its first letter as its access key (`&`, Windows' menu mnemonic): each letter is unique
/// among the items shown at once (Stop and Start never are).
fn access_key(title: &str) -> String {
    format!("&{title}")
}

fn update_notice_parts(status: &UpdateStatus) -> (String, bool, String) {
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

fn menu<M: Manager<Wry>>(
    manager: &M,
    rows: &[Row],
    update: &UpdateStatus,
) -> tauri::Result<Menu<Wry>> {
    let mut builder = MenuBuilder::new(manager);
    for (index, row) in rows.iter().enumerate() {
        builder = match row {
            // A text row shows an `&` of an error as itself, not as an access key.
            Row::Text(text) => builder.item(
                &MenuItemBuilder::with_id(format!("node-line-{index}"), text.replace('&', "&&"))
                    .enabled(false)
                    .build(manager)?,
            ),
            Row::Action { id, title } => builder.text(*id, access_key(title)),
        };
    }
    let (label, enabled, _) = update_notice_parts(update);
    let notice = MenuItemBuilder::with_id(UPDATE_NOTICE_ID, label.replace('&', "&&"))
        .enabled(enabled)
        .build(manager)?;
    builder
        .separator()
        .item(&notice)
        .separator()
        .text(OPEN_ID, access_key("Open Hypomnema"))
        .text(CONNECTION_ID, access_key("Connection…"))
        .text(CHECK_UPDATES_ID, "Check for Updates…")
        .separator()
        .text(QUIT_ID, access_key("Quit Hypomnema"))
        .build()
}

pub fn build(app: &App, rows: &[Row]) -> tauri::Result<TrayHandles> {
    let initial_update = UpdateStatus::Idle;
    TrayIconBuilder::with_id(TRAY_ID)
        .icon(tauri::image::Image::from_bytes(include_bytes!(
            "../icons/32x32.png"
        ))?)
        .tooltip("Hypomnema")
        .menu(&menu(app, rows, &initial_update)?)
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
            UPDATE_NOTICE_ID => handle_update_action(app),
            OPEN_ID => crate::show_main(app),
            CONNECTION_ID => crate::show_connection(app),
            CHECK_UPDATES_ID => crate::updates::spawn_check(app.clone(), true),
            QUIT_ID => crate::quit(app),
            id => crate::node_action(app, id),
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
    Ok(TrayHandles(Mutex::new(TrayState {
        rows: rows.to_vec(),
        update: initial_update,
    })))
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

fn rebuild(app: &AppHandle, rows: Vec<Row>, update: UpdateStatus) {
    let (_, _, tooltip) = update_notice_parts(&update);
    let handle = app.clone();
    if let Err(error) = app.run_on_main_thread(move || {
        let Some(tray) = handle.tray_by_id(TRAY_ID) else {
            return;
        };
        match menu(&handle, &rows, &update) {
            Ok(menu) => {
                let _ = tray.set_menu(Some(menu));
                let _ = tray.set_tooltip(Some(tooltip));
            }
            Err(error) => eprintln!("Could not update the tray menu: {error}"),
        }
    }) {
        eprintln!("Could not refresh tray menu: {error}");
    }
}

pub fn refresh_update(app: &AppHandle, status: &UpdateStatus) {
    let Some(handles) = app.try_state::<TrayHandles>() else {
        return;
    };
    let rows = {
        let mut state = handles
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        state.update = status.clone();
        state.rows.clone()
    };
    rebuild(app, rows, status.clone());
}

/// Shows the Node's new rows.
pub fn update(app: &AppHandle, rows: Vec<Row>) {
    let Some(handles) = app.try_state::<TrayHandles>() else {
        return;
    };
    let update_status = {
        let mut state = handles
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        state.rows = rows.clone();
        state.update.clone()
    };
    rebuild(app, rows, update_status);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tray_error_labels_match_failure_stage() {
        assert_eq!(
            update_notice_parts(&UpdateStatus::error(UpdateErrorStage::Check, "offline")).0,
            "Couldn't check for updates"
        );
        assert_eq!(
            update_notice_parts(&UpdateStatus::error(UpdateErrorStage::Download, "timeout")).0,
            "Couldn't download update"
        );
        assert_eq!(
            update_notice_parts(&UpdateStatus::error(UpdateErrorStage::Install, "denied")).0,
            "Couldn't install update"
        );
    }
}
