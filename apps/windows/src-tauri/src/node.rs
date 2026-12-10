//! Runs the Node the app carries as its child (issue #2365), as the Mac app's `NodeSupervisor.swift` does (issue
//! #2363) and OpenClaw's Tauri app runs its desktop node (`apps/linux/src-tauri/src/desktop_node.rs:267-285`,
//! `desktop_node_process.rs`): the bundled `hypomnema-node.exe` (a Tauri `externalBin`, beside the app's own exe)
//! starts with the app once the computer is paired, starts again with a bounded backoff when it ends by itself,
//! and ends when the owner stops it or the app quits. On Windows it runs in the app's Job Object (`job.rs`): the
//! owner's Stop ends the Node alone, so its workers' shims stay and the next Node takes them back, as on the Mac;
//! Quit ends the Job, the Node and every worker with it.

use crate::node_state::{self, Decision, Phase, RestartPolicy, Row, StatusFile, Summary};
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Seek, SeekFrom};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::Mutex;
use std::thread;
use std::time::{Duration, Instant};

/// Where the Node keeps its configuration and token, state, worktrees and its own agent CLIs: outside the app's
/// install folder, so a new version of the app finds them (the Codex review's P1-2 on #2266), under
/// `%LOCALAPPDATA%` as the issue asks, named as the Mac app's `Application Support/Hypomnema/Node`.
pub fn home() -> Option<PathBuf> {
    std::env::var_os("LOCALAPPDATA")
        .map(|local| PathBuf::from(local).join("Hypomnema").join("Node"))
}

/// The bundled Node: Tauri puts an `externalBin` beside the app's exe without its target triple
/// (`develop/sidecar.mdx`).
pub fn executable() -> Result<PathBuf, String> {
    let exe = std::env::current_exe().map_err(|error| error.to_string())?;
    let dir = exe.parent().ok_or("The app's folder is unknown.")?;
    Ok(dir.join(if cfg!(windows) {
        "hypomnema-node.exe"
    } else {
        "hypomnema-node"
    }))
}

const STOPPED_BY_OWNER: &str = "stopped-by-owner";
const LOG: &str = "node.log";
const MAX_LOG_BYTES: u64 = 10 << 20;
/// How long Quit waits for the Job to empty, as OpenClaw's `stop` waits for its tree.
const QUIT_WAIT: Duration = Duration::from_secs(10);

#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

struct Inner {
    paired: bool,
    phase: Phase,
    child: Option<Child>,
    started_at: Instant,
    /// Where the running Node's lines begin in its log.
    log_start: u64,
    policy: RestartPolicy,
    restart_at: Option<Instant>,
    status: Option<StatusFile>,
    /// A pairing under way, or why the last one failed.
    note: Option<String>,
    pairing: bool,
}

pub struct Supervisor {
    executable: PathBuf,
    home: PathBuf,
    inner: Mutex<Inner>,
    #[cfg(windows)]
    job: Result<crate::job::Job, String>,
}

impl Supervisor {
    pub fn new(executable: PathBuf, home: PathBuf) -> Self {
        Self::with_policy(executable, home, RestartPolicy::default())
    }

    pub(crate) fn with_policy(executable: PathBuf, home: PathBuf, policy: RestartPolicy) -> Self {
        let paired = home.join("config.json").exists();
        Self {
            executable,
            home,
            inner: Mutex::new(Inner {
                paired,
                phase: Phase::Stopped,
                child: None,
                started_at: Instant::now(),
                log_start: 0,
                policy,
                restart_at: None,
                status: None,
                note: None,
                pairing: false,
            }),
            #[cfg(windows)]
            job: crate::job::Job::new(),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Inner> {
        self.inner
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// At the app's start: the Node runs when the computer is paired and the owner did not stop it.
    pub fn start_if_wanted(&self) {
        let mut inner = self.lock();
        if inner.paired && !self.home.join(STOPPED_BY_OWNER).exists() {
            self.launch(&mut inner);
        }
    }

    /// The owner starts the Node.
    pub fn start(&self) {
        let _ = fs::remove_file(self.home.join(STOPPED_BY_OWNER));
        let mut inner = self.lock();
        inner.policy.reset();
        self.launch(&mut inner);
    }

    /// The owner stops the Node; it stays stopped, also at the app's next start, until the owner starts it.
    pub fn stop(&self) {
        let _ = fs::write(self.home.join(STOPPED_BY_OWNER), b"");
        let mut inner = self.lock();
        inner.policy.reset();
        Self::end(&mut inner);
    }

    /// The app quits: the Node and everything it started end with it, and the Node starts with the app next time.
    pub fn shutdown(&self) {
        let mut inner = self.lock();
        inner.restart_at = None;
        #[cfg(windows)]
        if let Ok(job) = &self.job {
            let _ = job.terminate();
            let deadline = Instant::now() + QUIT_WAIT;
            while job.processes().map(|count| count > 0).unwrap_or(false)
                && Instant::now() < deadline
            {
                thread::sleep(Duration::from_millis(25));
            }
        }
        Self::end(&mut inner);
    }

    /// Takes a pairing in hand; false when one is under way.
    pub fn begin_pairing(&self) -> bool {
        let mut inner = self.lock();
        if inner.pairing {
            return false;
        }
        inner.pairing = true;
        inner.note = Some("Pairing…".into());
        true
    }

    pub fn end_pairing(&self, error: Option<String>) {
        let mut inner = self.lock();
        inner.pairing = false;
        inner.note = error.map(|why| format!("Pairing failed: {why}"));
    }

    /// Hands a node's token to the Node and starts it: `hypomnema-node init --app` writes its configuration with the
    /// token from its environment, so that it is never on a command line, on screen or in a file the owner handles
    /// (the architect's answer 2 on #2266), and the Node runs only its own agent CLIs and never updates itself.
    pub fn pair(&self, server: &str, token: &str) -> Result<(), String> {
        {
            let mut inner = self.lock();
            Self::end(&mut inner);
        }
        fs::create_dir_all(&self.home)
            .map_err(|error| format!("Could not make the Node's folder: {error}"))?;
        let mut command = Command::new(&self.executable);
        command
            .args(["init", "--url", server, "--home"])
            .arg(&self.home)
            .arg("--app")
            .env("HYPOMNEMA_NODE_TOKEN", token)
            .stdin(Stdio::null());
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            command.creation_flags(CREATE_NO_WINDOW);
        }
        let output = command
            .output()
            .map_err(|error| format!("The Node could not run: {error}"))?;
        if !output.status.success() {
            let said = String::from_utf8_lossy(&output.stderr).trim().to_string();
            return Err(if said.is_empty() {
                "The Node could not be configured.".to_string()
            } else {
                said
            });
        }
        self.lock().paired = true;
        self.start();
        Ok(())
    }

    /// Follows the Node: whether it ended, a restart that is due, what it says. Called every half second; returns
    /// the tray's rows.
    pub fn tick(&self) -> Vec<Row> {
        let mut inner = self.lock();
        let exited = match inner.child.as_mut().map(Child::try_wait) {
            Some(Ok(Some(status))) => Some(match status.code() {
                Some(code) => format!("The node ended with code {code}."),
                None => "The node was killed.".to_string(),
            }),
            Some(Err(error)) => Some(format!("The node could not be followed: {error}")),
            _ => None,
        };
        if let Some(exit) = exited {
            inner.child = None;
            let why = self.last_error(inner.log_start).unwrap_or(exit);
            let ran_for = inner.started_at.elapsed();
            match inner.policy.node_ended(ran_for) {
                Decision::RestartAfter(delay) => {
                    inner.phase = Phase::Restarting(why);
                    inner.restart_at = Some(Instant::now() + delay);
                }
                Decision::GiveUp => inner.phase = Phase::GaveUp(why),
            }
        }
        if inner.restart_at.is_some_and(|at| Instant::now() >= at) {
            self.launch(&mut inner);
        }
        if inner.child.is_some() {
            inner.status = fs::read(self.home.join(node_state::STATUS_FILE))
                .ok()
                .and_then(|body| StatusFile::parse(&body));
        }
        let summary = Summary::new(inner.paired, &inner.phase, inner.status.as_ref());
        node_state::rows(&summary, inner.note.as_deref())
    }

    fn launch(&self, inner: &mut Inner) {
        if !inner.paired || inner.child.is_some() {
            return;
        }
        inner.restart_at = None;
        match self.spawn() {
            Ok((child, log_start)) => {
                inner.phase = Phase::Running { pid: child.id() };
                inner.child = Some(child);
                inner.log_start = log_start;
                inner.started_at = Instant::now();
                inner.status = None;
            }
            Err(why) => inner.phase = Phase::GaveUp(format!("The node could not start: {why}")),
        }
    }

    fn spawn(&self) -> Result<(Child, u64), String> {
        fs::create_dir_all(&self.home).map_err(|error| error.to_string())?;
        let log = self.open_log().map_err(|error| error.to_string())?;
        let log_start = log.metadata().map(|meta| meta.len()).unwrap_or(0);
        let mut command = Command::new(&self.executable);
        command
            .args(["run", "--home"])
            .arg(&self.home)
            .stdin(Stdio::null())
            .stdout(log.try_clone().map_err(|error| error.to_string())?)
            .stderr(log);
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            let job = self.job.as_ref().map_err(Clone::clone)?;
            command.creation_flags(crate::job::CREATION_FLAGS);
            let mut child = command.spawn().map_err(|error| error.to_string())?;
            if let Err(error) = job.admit_and_resume(&child) {
                let _ = child.kill();
                let _ = child.wait();
                return Err(error);
            }
            Ok((child, log_start))
        }
        #[cfg(not(windows))]
        {
            let child = command.spawn().map_err(|error| error.to_string())?;
            Ok((child, log_start))
        }
    }

    /// Ends the running Node alone; its end is not taken for a crash.
    fn end(inner: &mut Inner) {
        inner.restart_at = None;
        if let Some(mut child) = inner.child.take() {
            let _ = child.kill();
            let _ = child.wait();
        }
        inner.phase = Phase::Stopped;
        inner.status = None;
    }

    /// The Node's log, appended to, and set aside once it is large.
    fn open_log(&self) -> std::io::Result<File> {
        let path = self.home.join(LOG);
        if fs::metadata(&path).is_ok_and(|meta| meta.len() > MAX_LOG_BYTES) {
            let _ = fs::rename(&path, self.home.join(format!("{LOG}.1")));
        }
        OpenOptions::new().create(true).append(true).open(path)
    }

    /// The line the Node said last on its way out, read from its log after where it began.
    fn last_error(&self, start: u64) -> Option<String> {
        read_tail(&self.home.join(LOG), start).and_then(|tail| node_state::last_error(&tail))
    }

    #[cfg(test)]
    pub(crate) fn phase(&self) -> Phase {
        self.lock().phase.clone()
    }

    #[cfg(test)]
    pub(crate) fn pid(&self) -> Option<u32> {
        match self.lock().phase {
            Phase::Running { pid } => Some(pid),
            _ => None,
        }
    }

    #[cfg(test)]
    pub(crate) fn paired(&self) -> bool {
        self.lock().paired
    }

    #[cfg(all(test, windows))]
    pub(crate) fn job_processes(&self) -> Option<u32> {
        self.job.as_ref().ok().and_then(|job| job.processes().ok())
    }
}

fn read_tail(path: &Path, start: u64) -> Option<String> {
    let mut file = File::open(path).ok()?;
    let size = file.metadata().ok()?.len();
    file.seek(SeekFrom::Start(start.max(size.saturating_sub(16_384))))
        .ok()?;
    let mut tail = Vec::new();
    file.read_to_end(&mut tail).ok()?;
    Some(String::from_utf8_lossy(&tail).into_owned())
}

#[cfg(test)]
pub(crate) mod test_support {
    use super::*;
    use std::sync::atomic::{AtomicU64, Ordering};
    use std::sync::OnceLock;

    static NEXT_DIR: AtomicU64 = AtomicU64::new(1);
    static FAKE_NODE: OnceLock<PathBuf> = OnceLock::new();

    const FAKE_NODE_SRC: &str = r##"
use std::env;
use std::fs;
use std::path::PathBuf;
use std::process::{self, Command, Stdio};
use std::thread;
use std::time::Duration;

fn arg_after(args: &[String], flag: &str) -> PathBuf {
    let pos = args
        .iter()
        .position(|arg| arg == flag)
        .expect("missing flag");
    PathBuf::from(&args[pos + 1])
}

fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    match args.first().map(String::as_str) {
        Some("init") => {
            let home = arg_after(&args, "--home");
            if let Ok(reason) = fs::read_to_string(home.join("init-fail")) {
                let reason = reason.trim();
                if !reason.is_empty() {
                    eprintln!("{reason}");
                }
                process::exit(1);
            }
            fs::write(home.join("init-args"), args.join(" ")).expect("write init-args");
            let token = env::var("HYPOMNEMA_NODE_TOKEN").unwrap_or_default();
            fs::write(home.join("init-token"), token).expect("write init-token");
            fs::write(home.join("config.json"), "{}").expect("write config.json");
            println!("configuration written to {}", home.display());
        }
        Some("run") => {
            let home = arg_after(&args, "--home");
            if home.join("fail").exists() {
                eprintln!("hypomnema-node: the node token was refused");
                process::exit(1);
            }
            if home.join("spawn-child").exists() {
                let exe = env::current_exe().expect("current_exe");
                let child = Command::new(exe)
                    .arg("sleep")
                    .stdin(Stdio::null())
                    .stdout(Stdio::null())
                    .stderr(Stdio::null())
                    .spawn()
                    .expect("spawn grandchild");
                fs::write(home.join("child-pid"), child.id().to_string()).expect("write child-pid");
            }
            let status = format!(
                r#"{{"pid":{},"connected":true,"workers":1,"clis":[]}}"#,
                process::id()
            );
            fs::write(home.join("app-status.json"), status).expect("write app-status.json");
            thread::sleep(Duration::from_secs(600));
        }
        Some("sleep") => {
            thread::sleep(Duration::from_secs(600));
        }
        other => {
            eprintln!("unexpected subcommand: {other:?}");
            process::exit(2);
        }
    }
}
"##;

    pub(crate) struct TempDir(PathBuf);

    impl TempDir {
        pub(crate) fn new(prefix: &str) -> Self {
            let id = NEXT_DIR.fetch_add(1, Ordering::Relaxed);
            let path = std::env::temp_dir()
                .join(format!("hypomnema-{prefix}-{}-{id}", std::process::id()));
            fs::create_dir_all(&path).expect("create temp dir");
            Self(path)
        }

        pub(crate) fn path(&self) -> &Path {
            &self.0
        }
    }

    impl Drop for TempDir {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    fn rustc_path() -> PathBuf {
        if let Some(rustc) = std::env::var_os("RUSTC") {
            return PathBuf::from(rustc);
        }
        if let Some(cargo) = std::env::var_os("CARGO") {
            let candidate = PathBuf::from(cargo).with_file_name(if cfg!(windows) {
                "rustc.exe"
            } else {
                "rustc"
            });
            if candidate.exists() {
                return candidate;
            }
        }
        PathBuf::from("rustc")
    }

    /// Compiles the stand-in `hypomnema-node` executable once per test process, matching the Mac
    /// suite's fake node script (`apps/macos/Tests/NodeSupervisorTests.swift`).
    pub(crate) fn fake_node_exe() -> PathBuf {
        FAKE_NODE
            .get_or_init(|| {
                let dir = std::env::temp_dir()
                    .join(format!("hypomnema-fake-node-bin-{}", std::process::id()));
                fs::create_dir_all(&dir).expect("create fake node dir");
                let src = dir.join("fake_node.rs");
                let exe = dir.join(if cfg!(windows) {
                    "hypomnema-node.exe"
                } else {
                    "hypomnema-node"
                });
                fs::write(&src, FAKE_NODE_SRC).expect("write fake node source");
                let output = Command::new(rustc_path())
                    .arg("--edition=2021")
                    .arg(&src)
                    .arg("-o")
                    .arg(&exe)
                    .output()
                    .expect("run rustc for fake node");
                assert!(
                    output.status.success(),
                    "rustc failed: {}",
                    String::from_utf8_lossy(&output.stderr)
                );
                exe
            })
            .clone()
    }

    pub(crate) fn eventually(what: &str, timeout: Duration, mut check: impl FnMut() -> bool) {
        let deadline = Instant::now() + timeout;
        while !check() {
            assert!(Instant::now() < deadline, "timed out waiting: {what}");
            thread::sleep(Duration::from_millis(25));
        }
    }

    #[cfg(windows)]
    pub(crate) fn is_process_alive(pid: u32) -> bool {
        use windows::Win32::Foundation::{CloseHandle, STILL_ACTIVE};
        use windows::Win32::System::Threading::{
            GetExitCodeProcess, OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION,
        };
        let Ok(handle) = (unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, false, pid) })
        else {
            return false;
        };
        let mut code = 0;
        let ok = unsafe { GetExitCodeProcess(handle, &mut code) }.is_ok();
        let _ = unsafe { CloseHandle(handle) };
        ok && code == STILL_ACTIVE.0 as u32
    }

    #[cfg(windows)]
    pub(crate) fn kill_process(pid: u32) {
        use windows::Win32::Foundation::CloseHandle;
        use windows::Win32::System::Threading::{
            OpenProcess, TerminateProcess, WaitForSingleObject, PROCESS_SYNCHRONIZE,
            PROCESS_TERMINATE,
        };
        let handle = unsafe { OpenProcess(PROCESS_TERMINATE | PROCESS_SYNCHRONIZE, false, pid) }
            .expect("open process to kill");
        unsafe { TerminateProcess(handle, 1) }.expect("terminate process");
        unsafe { WaitForSingleObject(handle, 5_000) };
        let _ = unsafe { CloseHandle(handle) };
    }
}

#[cfg(test)]
mod tests {
    use super::test_support::{eventually, fake_node_exe, TempDir};
    use super::*;
    use crate::node_state::{MACHINES_ID, PAIR_ID, START_ID};

    fn fast_policy(maximum_restarts: u32, delay_ms: u64) -> RestartPolicy {
        let mut policy = RestartPolicy::default();
        policy.maximum_restarts = maximum_restarts;
        policy.initial_delay = Duration::from_millis(delay_ms);
        policy.maximum_delay = Duration::from_millis(delay_ms * 2);
        policy
    }

    fn text_rows(rows: &[Row]) -> Vec<&str> {
        rows.iter()
            .filter_map(|row| match row {
                Row::Text(text) => Some(text.as_str()),
                Row::Action { .. } => None,
            })
            .collect()
    }

    fn action_ids(rows: &[Row]) -> Vec<&'static str> {
        rows.iter()
            .filter_map(|row| match row {
                Row::Action { id, .. } => Some(*id),
                Row::Text(_) => None,
            })
            .collect()
    }

    #[test]
    fn pairing_hands_token_via_env_runs_until_stopped_and_restarts_when_killed() {
        let dir = TempDir::new("supervisor-lifecycle");
        let home = dir.path().join("home");
        let supervisor = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(5, 80));

        assert!(!supervisor.paired());
        let rows = supervisor.tick();
        assert_eq!(text_rows(&rows), vec!["Node: Not paired"]);
        assert_eq!(action_ids(&rows), vec![PAIR_ID]);

        supervisor
            .pair("http://127.0.0.1:4180/", "hyp_node_v1_secret")
            .expect("pair succeeds");
        assert!(supervisor.paired());
        assert_eq!(
            fs::read_to_string(home.join("init-token")).expect("init-token"),
            "hyp_node_v1_secret"
        );
        let init_args = fs::read_to_string(home.join("init-args")).expect("init-args");
        assert!(
            !init_args.contains("hyp_node_v1_secret"),
            "token must not appear on the command line: {init_args}"
        );
        assert!(init_args.ends_with("--app"), "{init_args}");

        eventually("connected", Duration::from_secs(10), || {
            let rows = supervisor.tick();
            text_rows(&rows).contains(&"Node: Connected")
        });
        let rows = supervisor.tick();
        assert!(text_rows(&rows).contains(&"1 worker running"));
        let first = supervisor.pid().expect("running pid");

        // Killed externally, it restarts after the backoff delay.
        #[cfg(windows)]
        test_support::kill_process(first);
        eventually("restarted with new pid", Duration::from_secs(10), || {
            supervisor.tick();
            supervisor.pid().is_some_and(|pid| pid != first)
        });
        let second = supervisor.pid().expect("restarted pid");
        eventually("reconnected", Duration::from_secs(10), || {
            text_rows(&supervisor.tick()).contains(&"Node: Connected")
        });

        // Stopped by the owner: ends and stays stopped, including across start_if_wanted.
        supervisor.stop();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        #[cfg(windows)]
        assert!(!test_support::is_process_alive(second));
        assert!(home.join(STOPPED_BY_OWNER).exists());
        thread::sleep(Duration::from_millis(200));
        supervisor.tick();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        supervisor.start_if_wanted();
        assert_eq!(supervisor.phase(), Phase::Stopped);

        // Started again by the owner, then shut down with the app.
        supervisor.start();
        assert!(!home.join(STOPPED_BY_OWNER).exists());
        let third = supervisor.pid().expect("started pid");
        assert_ne!(third, second);

        supervisor.shutdown();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        #[cfg(windows)]
        assert!(!test_support::is_process_alive(third));
        // App quit does not set stopped-by-owner, so the next launch starts the Node.
        assert!(!home.join(STOPPED_BY_OWNER).exists());
    }

    #[test]
    fn crashing_node_backs_off_and_gives_up_with_last_log_error() {
        let dir = TempDir::new("supervisor-giveup");
        let home = dir.path().join("home");
        let supervisor = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(2, 50));

        supervisor
            .pair("http://127.0.0.1:4180/", "hyp_node_v1_secret")
            .expect("pair");
        supervisor.stop();
        fs::write(home.join("fail"), b"").expect("write fail marker");

        supervisor.start();
        eventually("gave up", Duration::from_secs(10), || {
            supervisor.tick();
            matches!(supervisor.phase(), Phase::GaveUp(_))
        });

        assert_eq!(
            supervisor.phase(),
            Phase::GaveUp("the node token was refused".into())
        );
        let rows = supervisor.tick();
        assert_eq!(
            text_rows(&rows),
            vec!["Node: Error", "the node token was refused"]
        );
        assert_eq!(action_ids(&rows), vec![PAIR_ID, START_ID, MACHINES_ID]);

        // Stays given up on subsequent ticks.
        thread::sleep(Duration::from_millis(150));
        supervisor.tick();
        assert_eq!(
            supervisor.phase(),
            Phase::GaveUp("the node token was refused".into())
        );
        supervisor.shutdown();
    }

    #[test]
    fn stop_and_shutdown_cancel_pending_restart() {
        let dir = TempDir::new("supervisor-cancel-restart");
        let home = dir.path().join("home");
        let supervisor =
            Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(3, 300));

        supervisor
            .pair("http://127.0.0.1:4180/", "hyp_node_v1_secret")
            .expect("pair");
        supervisor.stop();
        fs::write(home.join("fail"), b"").expect("write fail marker");

        // Owner stop cancels a pending restart.
        supervisor.start();
        eventually("restarting", Duration::from_secs(10), || {
            supervisor.tick();
            matches!(supervisor.phase(), Phase::Restarting(_))
        });
        supervisor.stop();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        thread::sleep(Duration::from_millis(450));
        supervisor.tick();
        assert_eq!(
            supervisor.phase(),
            Phase::Stopped,
            "stop must cancel a pending restart"
        );

        // App shutdown also cancels a pending restart.
        supervisor.start();
        eventually("restarting again", Duration::from_secs(10), || {
            supervisor.tick();
            matches!(supervisor.phase(), Phase::Restarting(_))
        });
        supervisor.shutdown();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        thread::sleep(Duration::from_millis(450));
        supervisor.tick();
        assert_eq!(
            supervisor.phase(),
            Phase::Stopped,
            "shutdown must cancel a pending restart"
        );
    }

    #[cfg(windows)]
    #[test]
    fn stop_leaves_grandchild_alive_while_shutdown_terminates_job() {
        let dir = TempDir::new("supervisor-job-tree");
        let home = dir.path().join("home");
        fs::create_dir_all(&home).expect("create home");
        fs::write(home.join("config.json"), "{}").expect("write config");
        fs::write(home.join("spawn-child"), b"").expect("write spawn-child");

        let supervisor = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(3, 50));
        supervisor.start();
        let node_pid = supervisor.pid().expect("node pid");

        eventually("grandchild pid written", Duration::from_secs(10), || {
            home.join("child-pid").exists()
        });
        let child_pid: u32 = fs::read_to_string(home.join("child-pid"))
            .expect("read child-pid")
            .trim()
            .parse()
            .expect("parse child-pid");
        assert!(test_support::is_process_alive(child_pid));
        assert!(supervisor.job_processes().unwrap_or(0) >= 2);

        // Stop ends the Node alone; its worker shim stays alive for the next Node.
        supervisor.stop();
        assert_eq!(supervisor.phase(), Phase::Stopped);
        assert!(!test_support::is_process_alive(node_pid));
        thread::sleep(Duration::from_millis(200));
        assert!(
            test_support::is_process_alive(child_pid),
            "stop must leave grandchildren alive"
        );

        // Shutdown ends the Job Object and every process still in it.
        supervisor.shutdown();
        assert_eq!(supervisor.job_processes(), Some(0));
        assert!(
            !test_support::is_process_alive(child_pid),
            "shutdown must terminate the Job Object"
        );
    }

    #[test]
    fn start_if_wanted_respects_paired_and_stopped_by_owner() {
        let dir = TempDir::new("supervisor-start-if-wanted");
        let home = dir.path().join("home");
        fs::create_dir_all(&home).expect("create home");

        // Unpaired: does nothing.
        let unpaired = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(3, 50));
        unpaired.start_if_wanted();
        assert_eq!(unpaired.phase(), Phase::Stopped);

        // Paired but stopped-by-owner: does nothing.
        fs::write(home.join("config.json"), "{}").expect("write config");
        fs::write(home.join(STOPPED_BY_OWNER), b"").expect("write stopped marker");
        let stopped = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(3, 50));
        stopped.start_if_wanted();
        assert_eq!(stopped.phase(), Phase::Stopped);

        // Paired and not stopped-by-owner: launches.
        fs::remove_file(home.join(STOPPED_BY_OWNER)).expect("remove stopped marker");
        let wanted = Supervisor::with_policy(fake_node_exe(), home.clone(), fast_policy(3, 50));
        wanted.start_if_wanted();
        assert!(wanted.pid().is_some());
        wanted.shutdown();
    }

    #[test]
    fn pairing_lock_and_init_failure_surface_error() {
        let dir = TempDir::new("supervisor-pair-fail");
        let home = dir.path().join("home");
        fs::create_dir_all(&home).expect("create home");
        fs::write(home.join("init-fail"), "invalid token\n").expect("write init-fail");

        let supervisor = Supervisor::with_policy(fake_node_exe(), home, fast_policy(3, 50));
        assert!(supervisor.begin_pairing());
        assert!(!supervisor.begin_pairing());
        assert!(text_rows(&supervisor.tick()).contains(&"Pairing…"));

        let err = supervisor
            .pair("http://127.0.0.1:4180/", "bad")
            .expect_err("pair should fail");
        assert_eq!(err, "invalid token");
        assert!(!supervisor.paired());
        assert_eq!(supervisor.phase(), Phase::Stopped);

        supervisor.end_pairing(Some(err));
        assert!(text_rows(&supervisor.tick()).contains(&"Pairing failed: invalid token"));
        assert!(supervisor.begin_pairing());
        supervisor.end_pairing(None);
        supervisor.shutdown();
    }

    #[test]
    fn missing_executable_gives_up_with_error() {
        let dir = TempDir::new("supervisor-missing-exe");
        let home = dir.path().join("home");
        fs::create_dir_all(&home).expect("create home");
        fs::write(home.join("config.json"), "{}").expect("write config");

        let supervisor = Supervisor::with_policy(
            dir.path().join("does-not-exist.exe"),
            home,
            fast_policy(3, 50),
        );
        supervisor.start();
        match supervisor.phase() {
            Phase::GaveUp(why) => assert!(
                why.starts_with("The node could not start:"),
                "unexpected message: {why}"
            ),
            other => panic!("expected GaveUp, got {other:?}"),
        }
        supervisor.shutdown();
    }
}
