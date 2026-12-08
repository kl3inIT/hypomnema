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
                policy: RestartPolicy::default(),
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
