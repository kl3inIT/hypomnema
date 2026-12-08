//! In-app updates for the Windows app through the Tauri updater plugin: checks `latest.json` on
//! the fixed `windows-stable` GitHub Releases tag (never `/releases/latest`) at launch, every 12
//! hours, or when asked from the tray or About tab; downloads with progress; then quits, installs
//! and reopens on the new version (Orca `src/main/updater/updater-service.ts:80`; OpenClaw
//! `apps/linux/src-tauri/src/updater/builder.rs:9-10,59-70`, `updater.rs:295-308`; issue #2366).

use serde::Serialize;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tauri::{AppHandle, Emitter, Manager};
use tauri_plugin_updater::{Update, Updater, UpdaterExt};
use url::Url;

pub const UPDATE_STATUS_EVENT: &str = "update-status";
pub const CHECK_INTERVAL_SECS: u64 = 12 * 60 * 60;
const PLACEHOLDER_PUBKEY: &str = "REPLACE_WITH_TAURI_SIGNING_PUBLIC_KEY";

#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum UpdateStatus {
    Idle,
    Checking {
        message: String,
    },
    UpToDate {
        current: String,
        message: String,
    },
    Available {
        current: String,
        version: String,
        notes: Option<String>,
        message: String,
    },
    Downloading {
        version: String,
        downloaded: u64,
        total: Option<u64>,
        percent: Option<u8>,
        message: String,
    },
    ReadyToInstall {
        version: String,
        message: String,
    },
    Installing {
        version: String,
        message: String,
    },
    Error {
        detail: String,
        message: String,
    },
}

impl UpdateStatus {
    pub fn checking() -> Self {
        Self::Checking {
            message: "Checking for updates…".to_string(),
        }
    }

    pub fn up_to_date(current: impl Into<String>) -> Self {
        let current = current.into();
        let message = format!("Hypomnema {current} is the latest version.");
        Self::UpToDate { current, message }
    }

    pub fn available(
        current: impl Into<String>,
        version: impl Into<String>,
        notes: Option<String>,
    ) -> Self {
        let current = current.into();
        let version = version.into();
        let message = format!("Hypomnema {version} is available. You have {current}.");
        Self::Available {
            current,
            version,
            notes,
            message,
        }
    }

    pub fn downloading(version: impl Into<String>, downloaded: u64, total: Option<u64>) -> Self {
        let version = version.into();
        let percent = download_percent(downloaded, total);
        let message = match percent {
            Some(pct) => format!("Downloading Hypomnema {version}… {pct}%"),
            None => format!("Downloading Hypomnema {version}…"),
        };
        Self::Downloading {
            version,
            downloaded,
            total,
            percent,
            message,
        }
    }

    pub fn ready_to_install(version: impl Into<String>) -> Self {
        let version = version.into();
        let message = format!("Hypomnema {version} is ready to install.");
        Self::ReadyToInstall { version, message }
    }

    pub fn installing(version: impl Into<String>) -> Self {
        let version = version.into();
        let message = format!("Installing Hypomnema {version}…");
        Self::Installing { version, message }
    }

    pub fn error(detail: impl Into<String>) -> Self {
        let detail = detail.into();
        let message = if detail.is_empty() {
            "Couldn't check for updates.".to_string()
        } else {
            format!("Couldn't check for updates: {detail}")
        };
        Self::Error { detail, message }
    }
}

enum PendingUpdate {
    Available(Update),
    Ready { update: Update, bytes: Vec<u8> },
}

pub struct UpdateState {
    busy: AtomicBool,
    status: Mutex<UpdateStatus>,
    pending: Mutex<Option<PendingUpdate>>,
}

impl Default for UpdateState {
    fn default() -> Self {
        Self {
            busy: AtomicBool::new(false),
            status: Mutex::new(UpdateStatus::Idle),
            pending: Mutex::new(None),
        }
    }
}

impl UpdateState {
    pub fn status(&self) -> UpdateStatus {
        self.status.lock().expect("update status").clone()
    }

    fn set_status(&self, app: &AppHandle, next: UpdateStatus) {
        *self.status.lock().expect("update status") = next.clone();
        let _ = app.emit(UPDATE_STATUS_EVENT, &next);
        crate::tray::refresh_update(app, &next);
    }
}

struct BusyGuard<'a>(&'a AtomicBool);

impl Drop for BusyGuard<'_> {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

pub fn download_percent(downloaded: u64, total: Option<u64>) -> Option<u8> {
    let total = total.filter(|total| *total > 0)?;
    let pct = downloaded.saturating_mul(100) / total;
    Some(pct.min(100) as u8)
}

pub fn should_check(last_check_epoch: Option<u64>, now_epoch: u64, force: bool) -> bool {
    if force {
        return true;
    }
    match last_check_epoch {
        Some(last) if last > 0 => now_epoch.saturating_sub(last) >= CHECK_INTERVAL_SECS,
        _ => true,
    }
}

pub fn is_placeholder_pubkey(pubkey: &str) -> bool {
    let trimmed = pubkey.trim();
    trimmed.is_empty() || trimmed == PLACEHOLDER_PUBKEY
}

fn now_epoch() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|duration| duration.as_secs())
        .unwrap_or(0)
}

fn last_check_path(app: &AppHandle) -> Option<PathBuf> {
    app.path()
        .app_local_data_dir()
        .ok()
        .map(|dir| dir.join("update-last-check"))
}

fn read_last_check(path: &Path) -> Option<u64> {
    std::fs::read_to_string(path).ok()?.trim().parse().ok()
}

fn write_last_check(path: &Path, epoch: u64) {
    if let Some(parent) = path.parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    let _ = std::fs::write(path, epoch.to_string());
}

fn configured_pubkey(app: &AppHandle) -> Option<String> {
    if let Ok(value) = std::env::var("HYPOMNEMA_UPDATER_PUBKEY") {
        if !value.trim().is_empty() {
            return Some(value);
        }
    }
    app.config()
        .plugins
        .0
        .get("updater")
        .and_then(|value| value.get("pubkey"))
        .and_then(|value| value.as_str())
        .map(str::to_string)
}

fn build_updater(app: &AppHandle) -> Result<Updater, String> {
    let pubkey = configured_pubkey(app).unwrap_or_default();
    if is_placeholder_pubkey(&pubkey) {
        return Err(
            "Updates are not configured yet (set plugins.updater.pubkey in tauri.conf.json)."
                .to_string(),
        );
    }
    let mut builder = app.updater_builder().pubkey(pubkey);
    if let Ok(raw) = std::env::var("HYPOMNEMA_UPDATER_ENDPOINT") {
        if !raw.trim().is_empty() {
            let url = Url::parse(raw.trim()).map_err(|error| error.to_string())?;
            builder = builder
                .endpoints(vec![url])
                .map_err(|error| error.to_string())?;
        }
    }
    builder.build().map_err(|error| error.to_string())
}

pub async fn check(app: &AppHandle, force: bool) -> Option<UpdateStatus> {
    let state = app.state::<UpdateState>();
    if state
        .busy
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return if force { Some(state.status()) } else { None };
    }
    let _guard = BusyGuard(&state.busy);

    let path = last_check_path(app);
    let now = now_epoch();
    let last = path.as_deref().and_then(read_last_check);
    if !should_check(last, now, force) {
        return None;
    }

    let updater = match build_updater(app) {
        Ok(updater) => updater,
        Err(detail) => {
            if force {
                let status = UpdateStatus::error(detail);
                state.set_status(app, status.clone());
                return Some(status);
            }
            return None;
        }
    };

    if force {
        state.set_status(app, UpdateStatus::checking());
    }

    let current = app.package_info().version.to_string();
    let status = match updater.check().await {
        Ok(Some(update)) => {
            if let Some(path) = path.as_deref() {
                write_last_check(path, now_epoch());
            }
            let version = update.version.clone();
            let notes = update.body.clone();
            *state.pending.lock().expect("pending update") = Some(PendingUpdate::Available(update));
            UpdateStatus::available(current, version, notes)
        }
        Ok(None) => {
            if let Some(path) = path.as_deref() {
                write_last_check(path, now_epoch());
            }
            *state.pending.lock().expect("pending update") = None;
            UpdateStatus::up_to_date(current)
        }
        Err(error) => UpdateStatus::error(error.to_string()),
    };

    state.set_status(app, status.clone());
    Some(status)
}

pub async fn download(app: &AppHandle) -> Result<UpdateStatus, String> {
    let state = app.state::<UpdateState>();
    if state
        .busy
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("Another update operation is already running.".to_string());
    }
    let _guard = BusyGuard(&state.busy);

    let update = match state.pending.lock().expect("pending update").take() {
        Some(PendingUpdate::Available(update)) => update,
        Some(ready @ PendingUpdate::Ready { .. }) => {
            let version = match &ready {
                PendingUpdate::Ready { update, .. } => update.version.clone(),
                PendingUpdate::Available(_) => unreachable!(),
            };
            *state.pending.lock().expect("pending update") = Some(ready);
            let status = UpdateStatus::ready_to_install(version);
            state.set_status(app, status.clone());
            return Ok(status);
        }
        None => return Err("No update is available to download.".to_string()),
    };

    let version = update.version.clone();
    state.set_status(app, UpdateStatus::downloading(&version, 0, None));

    let mut downloaded: u64 = 0;
    let progress_app = app.clone();
    let progress_version = version.clone();
    let result = update
        .download(
            |chunk_len, total| {
                downloaded = downloaded.saturating_add(chunk_len as u64);
                let next = UpdateStatus::downloading(&progress_version, downloaded, total);
                progress_app
                    .state::<UpdateState>()
                    .set_status(&progress_app, next);
            },
            || {},
        )
        .await;

    match result {
        Ok(bytes) => {
            *state.pending.lock().expect("pending update") =
                Some(PendingUpdate::Ready { update, bytes });
            let status = UpdateStatus::ready_to_install(version);
            state.set_status(app, status.clone());
            Ok(status)
        }
        Err(error) => {
            let detail = error.to_string();
            *state.pending.lock().expect("pending update") = Some(PendingUpdate::Available(update));
            let status = UpdateStatus::error(detail.clone());
            state.set_status(app, status);
            Err(detail)
        }
    }
}

pub fn install(app: &AppHandle) -> Result<(), String> {
    let state = app.state::<UpdateState>();
    if state
        .busy
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("Another update operation is already running.".to_string());
    }

    let (update, bytes) = match state.pending.lock().expect("pending update").take() {
        Some(PendingUpdate::Ready { update, bytes }) => (update, bytes),
        other => {
            *state.pending.lock().expect("pending update") = other;
            state.busy.store(false, Ordering::SeqCst);
            return Err("No downloaded update is ready to install.".to_string());
        }
    };

    let version = update.version.clone();
    state.set_status(app, UpdateStatus::installing(&version));

    let handle = app.clone();
    // Installation may block or ask the main thread for native platform work (OpenClaw updater.rs:298).
    // Stop the bundled Node before NSIS replaces its binary.
    std::thread::spawn(move || {
        if let Some(s) = handle.try_state::<Arc<crate::node::Supervisor>>() {
            s.shutdown();
        }
        match update.install(&bytes) {
            Ok(()) => handle.restart(),
            Err(error) => {
                if let Some(s) = handle.try_state::<Arc<crate::node::Supervisor>>() {
                    s.start_if_wanted();
                }
                let state = handle.state::<UpdateState>();
                *state.pending.lock().expect("pending update") =
                    Some(PendingUpdate::Ready { update, bytes });
                state.busy.store(false, Ordering::SeqCst);
                state.set_status(&handle, UpdateStatus::error(error.to_string()));
            }
        }
    });
    Ok(())
}

pub fn spawn_check(app: AppHandle, force: bool) {
    tauri::async_runtime::spawn(async move {
        let _ = check(&app, force).await;
    });
}

pub fn start_background_loop(app: AppHandle) {
    tauri::async_runtime::spawn(async move {
        let _ = check(&app, false).await;
        loop {
            std::thread::sleep(Duration::from_secs(CHECK_INTERVAL_SECS));
            let _ = check(&app, false).await;
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn download_percent_handles_bounds_and_unknown_total() {
        assert_eq!(download_percent(0, None), None);
        assert_eq!(download_percent(10, Some(0)), None);
        assert_eq!(download_percent(0, Some(200)), Some(0));
        assert_eq!(download_percent(50, Some(200)), Some(25));
        assert_eq!(download_percent(250, Some(200)), Some(100));
    }

    #[test]
    fn throttle_respects_12_hour_interval_and_force() {
        assert!(should_check(None, 1_000, false));
        assert!(!should_check(
            Some(1_000),
            1_000 + CHECK_INTERVAL_SECS - 1,
            false
        ));
        assert!(should_check(
            Some(1_000),
            1_000 + CHECK_INTERVAL_SECS,
            false
        ));
        assert!(should_check(Some(1_000), 1_001, true));
    }

    #[test]
    fn placeholder_pubkey_is_detected() {
        assert!(is_placeholder_pubkey(""));
        assert!(is_placeholder_pubkey("   "));
        assert!(is_placeholder_pubkey(PLACEHOLDER_PUBKEY));
        assert!(!is_placeholder_pubkey(
            "dW50cnVzdGVkIGNvbW1lbnQ6IG1pbmlzaWdu"
        ));
    }

    #[test]
    fn update_status_serializes_with_kind_and_message() {
        let available = serde_json::to_value(UpdateStatus::available("0.1.0", "0.2.0", None))
            .expect("serialize");
        assert_eq!(available["kind"], "available");
        assert_eq!(
            available["message"],
            "Hypomnema 0.2.0 is available. You have 0.1.0."
        );

        let downloading = serde_json::to_value(UpdateStatus::downloading("0.2.0", 50, Some(100)))
            .expect("serialize");
        assert_eq!(downloading["kind"], "downloading");
        assert_eq!(downloading["percent"], 50);
        assert_eq!(downloading["message"], "Downloading Hypomnema 0.2.0… 50%");

        let ready =
            serde_json::to_value(UpdateStatus::ready_to_install("0.2.0")).expect("serialize");
        assert_eq!(ready["kind"], "ready_to_install");
        assert_eq!(ready["message"], "Hypomnema 0.2.0 is ready to install.");
    }
}
