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

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum UpdateErrorStage {
    Check,
    Download,
    Install,
}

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
        stage: UpdateErrorStage,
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

    pub fn error(stage: UpdateErrorStage, detail: impl Into<String>) -> Self {
        let detail = detail.into();
        let prefix = match stage {
            UpdateErrorStage::Check => "Couldn't check for updates",
            UpdateErrorStage::Download => "Couldn't download update",
            UpdateErrorStage::Install => "Couldn't install update",
        };
        let message = if detail.is_empty() {
            format!("{prefix}.")
        } else {
            format!("{prefix}: {detail}")
        };
        Self::Error {
            stage,
            detail,
            message,
        }
    }
}

enum PendingSlot<U> {
    Available(U),
    Ready { update: U, bytes: Vec<u8> },
}

type PendingUpdate = PendingSlot<Update>;

fn apply_check_found<U>(
    pending: &mut Option<PendingSlot<U>>,
    current: String,
    found: U,
    version_of: impl Fn(&U) -> &str,
    notes_of: impl Fn(&U) -> Option<String>,
) -> UpdateStatus {
    let found_version = version_of(&found).to_string();
    if let Some(PendingSlot::Ready { update, .. }) = pending.as_ref() {
        if version_of(update) == found_version {
            return UpdateStatus::ready_to_install(found_version);
        }
    }
    let notes = notes_of(&found);
    *pending = Some(PendingSlot::Available(found));
    UpdateStatus::available(current, found_version, notes)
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

pub fn next_check_delay(last_check_epoch: Option<u64>, now_epoch: u64) -> Duration {
    match last_check_epoch {
        Some(last) if last > 0 => {
            let elapsed = now_epoch.saturating_sub(last);
            if elapsed >= CHECK_INTERVAL_SECS {
                Duration::from_secs(CHECK_INTERVAL_SECS)
            } else {
                Duration::from_secs(CHECK_INTERVAL_SECS - elapsed)
            }
        }
        _ => Duration::from_secs(CHECK_INTERVAL_SECS),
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
                let status = UpdateStatus::error(UpdateErrorStage::Check, detail);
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
            let mut pending = state.pending.lock().expect("pending update");
            apply_check_found(
                &mut pending,
                current,
                update,
                |u| &u.version,
                |u| u.body.clone(),
            )
        }
        Ok(None) => {
            if let Some(path) = path.as_deref() {
                write_last_check(path, now_epoch());
            }
            *state.pending.lock().expect("pending update") = None;
            UpdateStatus::up_to_date(current)
        }
        Err(error) => {
            if !force
                && matches!(
                    state.pending.lock().expect("pending update").as_ref(),
                    Some(PendingSlot::Ready { .. })
                )
            {
                return None;
            }
            UpdateStatus::error(UpdateErrorStage::Check, error.to_string())
        }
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
            let status = UpdateStatus::error(UpdateErrorStage::Download, detail.clone());
            state.set_status(app, status);
            Err(detail)
        }
    }
}

fn perform_install<F, R>(
    supervisor: Option<&crate::node::Supervisor>,
    install: F,
    restart: R,
) -> Result<(), String>
where
    F: FnOnce() -> Result<(), String>,
    R: FnOnce(),
{
    if let Some(s) = supervisor {
        s.shutdown();
    }
    match install() {
        Ok(()) => {
            restart();
            Ok(())
        }
        Err(error) => {
            if let Some(s) = supervisor {
                s.start_if_wanted();
            }
            Err(error)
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
        let supervisor = handle.try_state::<Arc<crate::node::Supervisor>>();
        if let Err(error) = perform_install(
            supervisor.as_deref().map(Arc::as_ref),
            || update.install(&bytes).map_err(|error| error.to_string()),
            || handle.restart(),
        ) {
            let state = handle.state::<UpdateState>();
            *state.pending.lock().expect("pending update") =
                Some(PendingUpdate::Ready { update, bytes });
            state.busy.store(false, Ordering::SeqCst);
            state.set_status(
                &handle,
                UpdateStatus::error(UpdateErrorStage::Install, error),
            );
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
    std::thread::spawn(move || loop {
        let _ = tauri::async_runtime::block_on(check(&app, false));
        let last = last_check_path(&app).as_deref().and_then(read_last_check);
        std::thread::sleep(next_check_delay(last, now_epoch()));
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

    #[test]
    fn next_check_delay_computes_remaining_time_and_avoids_busy_loop() {
        let full = Duration::from_secs(CHECK_INTERVAL_SECS);
        assert_eq!(next_check_delay(None, 1_000), full);
        assert_eq!(next_check_delay(Some(0), 1_000), full);
        // 11 hours elapsed -> wait the remaining 1 hour.
        let eleven_hours = 11 * 60 * 60;
        assert_eq!(
            next_check_delay(Some(1_000), 1_000 + eleven_hours),
            Duration::from_secs(60 * 60)
        );
        // Already due (e.g. failed check) -> full interval instead of busy-looping.
        assert_eq!(
            next_check_delay(Some(1_000), 1_000 + CHECK_INTERVAL_SECS),
            full
        );
        // Clock jumped backward -> full interval without underflow.
        assert_eq!(next_check_delay(Some(2_000), 1_000), full);
    }

    #[test]
    fn recheck_keeps_downloaded_update_when_version_matches_and_replaces_when_newer() {
        #[derive(Debug, PartialEq, Eq)]
        struct FakeUpdate {
            version: &'static str,
            notes: Option<&'static str>,
        }

        let mut pending = Some(PendingSlot::Ready {
            update: FakeUpdate {
                version: "0.2.0",
                notes: Some("initial"),
            },
            bytes: vec![1, 2, 3, 4],
        });

        let same = apply_check_found(
            &mut pending,
            "0.1.0".to_string(),
            FakeUpdate {
                version: "0.2.0",
                notes: Some("refetched"),
            },
            |u| u.version,
            |u| u.notes.map(str::to_string),
        );
        assert_eq!(same, UpdateStatus::ready_to_install("0.2.0"));
        match pending.as_ref() {
            Some(PendingSlot::Ready { update, bytes }) => {
                assert_eq!(update.version, "0.2.0");
                assert_eq!(bytes, &vec![1, 2, 3, 4]);
            }
            _ => panic!("expected downloaded update bytes to be preserved"),
        }

        let newer = apply_check_found(
            &mut pending,
            "0.1.0".to_string(),
            FakeUpdate {
                version: "0.3.0",
                notes: Some("newer release"),
            },
            |u| u.version,
            |u| u.notes.map(str::to_string),
        );
        assert_eq!(
            newer,
            UpdateStatus::available("0.1.0", "0.3.0", Some("newer release".to_string()))
        );
        assert!(matches!(
            pending.as_ref(),
            Some(PendingSlot::Available(FakeUpdate {
                version: "0.3.0",
                ..
            }))
        ));
    }

    #[test]
    fn error_status_uses_stage_specific_wording() {
        assert_eq!(
            UpdateStatus::error(UpdateErrorStage::Check, "offline"),
            UpdateStatus::Error {
                stage: UpdateErrorStage::Check,
                detail: "offline".to_string(),
                message: "Couldn't check for updates: offline".to_string(),
            }
        );
        assert_eq!(
            UpdateStatus::error(UpdateErrorStage::Download, "timeout"),
            UpdateStatus::Error {
                stage: UpdateErrorStage::Download,
                detail: "timeout".to_string(),
                message: "Couldn't download update: timeout".to_string(),
            }
        );
        assert_eq!(
            UpdateStatus::error(UpdateErrorStage::Install, "denied"),
            UpdateStatus::Error {
                stage: UpdateErrorStage::Install,
                detail: "denied".to_string(),
                message: "Couldn't install update: denied".to_string(),
            }
        );
        assert_eq!(
            UpdateStatus::error(UpdateErrorStage::Download, ""),
            UpdateStatus::Error {
                stage: UpdateErrorStage::Download,
                detail: String::new(),
                message: "Couldn't download update.".to_string(),
            }
        );
    }

    #[test]
    fn install_shuts_down_node_before_installing_and_restarts_app_on_success() {
        use crate::node::test_support::{eventually, fake_node_exe, TempDir};
        use crate::node::Supervisor;
        use crate::node_state::{Phase, Row};

        let dir = TempDir::new("updates-install-ok");
        let home = dir.path().join("home");
        std::fs::create_dir_all(&home).expect("create home");
        std::fs::write(home.join("config.json"), "{}").expect("write config");

        let supervisor = Supervisor::new(fake_node_exe(), home);
        supervisor.start();
        eventually("connected before install", Duration::from_secs(10), || {
            supervisor
                .tick()
                .contains(&Row::Text("Node: Connected".into()))
        });
        let pid_before = supervisor.pid().expect("running pid");

        let mut saw_stopped_during_install = false;
        let mut restarted = false;
        let result = perform_install(
            Some(&supervisor),
            || {
                saw_stopped_during_install = supervisor.phase() == Phase::Stopped;
                #[cfg(windows)]
                {
                    assert!(!crate::node::test_support::is_process_alive(pid_before));
                    assert_eq!(supervisor.job_processes(), Some(0));
                }
                let _ = pid_before;
                Ok(())
            },
            || {
                restarted = true;
            },
        );

        assert_eq!(result, Ok(()));
        assert!(saw_stopped_during_install);
        assert!(restarted);
        assert_eq!(supervisor.phase(), Phase::Stopped);
    }

    #[test]
    fn install_failure_restarts_node_when_wanted_and_respects_owner_stop() {
        use crate::node::test_support::{eventually, fake_node_exe, TempDir};
        use crate::node::Supervisor;
        use crate::node_state::{Phase, Row};

        let dir = TempDir::new("updates-install-fail");
        let home = dir.path().join("home");
        std::fs::create_dir_all(&home).expect("create home");
        std::fs::write(home.join("config.json"), "{}").expect("write config");

        let supervisor = Supervisor::new(fake_node_exe(), home);
        supervisor.start();
        let pid_before = supervisor.pid().expect("running pid");

        // When install fails, the Node was shut down during install and is started again afterwards.
        let mut restarted = false;
        let result = perform_install(
            Some(&supervisor),
            || {
                assert_eq!(supervisor.phase(), Phase::Stopped);
                #[cfg(windows)]
                assert!(!crate::node::test_support::is_process_alive(pid_before));
                Err("NSIS failed".to_string())
            },
            || {
                restarted = true;
            },
        );

        assert_eq!(result, Err("NSIS failed".to_string()));
        assert!(!restarted);
        let pid_after = supervisor
            .pid()
            .expect("node restarted after failed install");
        assert_ne!(pid_after, pid_before);
        eventually(
            "reconnected after failed install",
            Duration::from_secs(10),
            || {
                supervisor
                    .tick()
                    .contains(&Row::Text("Node: Connected".into()))
            },
        );

        // If the owner had stopped the Node, a failed install must leave it stopped.
        supervisor.stop();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        let result = perform_install(
            Some(&supervisor),
            || Err("NSIS failed again".to_string()),
            || {
                restarted = true;
            },
        );
        assert_eq!(result, Err("NSIS failed again".to_string()));
        assert!(!restarted);
        assert_eq!(supervisor.phase(), Phase::Stopped);
        supervisor.shutdown();
    }
}
