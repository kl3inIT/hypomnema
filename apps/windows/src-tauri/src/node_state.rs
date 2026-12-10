//! What the tray says of the Node the app carries (issue #2365), with the same states, words and restart policy as
//! the Mac app's menu bar (`apps/shared/HypomnemaKit/Sources/HypomnemaKit/NodeStatus.swift`,
//! `NodeRestartPolicy.swift`, issue #2363), after OpenClaw's status rows (`docs/platforms/mac/menu-bar.md:18-24`)
//! and its Tauri tray's status line (`apps/linux/src-tauri/src/tray.rs:84-89`).

use serde::Deserialize;
use std::time::Duration;

/// What the Node writes in its home for the app (`internal/node/appstatus.go`, `app-status.json`).
#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize)]
pub struct StatusFile {
    pub pid: u32,
    pub connected: bool,
    #[serde(default)]
    pub error: Option<String>,
    #[serde(default)]
    pub workers: u32,
    #[serde(default)]
    pub clis: Vec<Cli>,
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize)]
pub struct Cli {
    pub name: String,
    /// `installing`, `ready` or `failed`.
    pub state: String,
    #[serde(default)]
    pub error: Option<String>,
}

pub const STATUS_FILE: &str = "app-status.json";

impl StatusFile {
    pub fn parse(body: &[u8]) -> Option<Self> {
        serde_json::from_slice(body).ok()
    }
}

/// Where the app's Node process is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Phase {
    /// Not running: never started, or the owner stopped it.
    Stopped,
    Running {
        pid: u32,
    },
    /// It ended by itself and starts again soon; why it ended.
    Restarting(String),
    /// It ended too often and is left stopped; why it ended last.
    GaveUp(String),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum State {
    NotPaired,
    Starting,
    Connected,
    Reconnecting,
    Stopped,
    Failed,
}

/// The Node's state, why when something is wrong, its workers and the agent CLIs it is still installing or could not.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Summary {
    pub state: State,
    pub detail: Option<String>,
    pub workers: u32,
    pub installing: Vec<String>,
    pub failed: Vec<String>,
}

impl Summary {
    fn of(state: State, detail: Option<String>) -> Self {
        Self {
            state,
            detail,
            workers: 0,
            installing: Vec::new(),
            failed: Vec::new(),
        }
    }

    /// A status file of another process, one before this one, is not read.
    pub fn new(paired: bool, phase: &Phase, status: Option<&StatusFile>) -> Self {
        if !paired {
            return Self::of(State::NotPaired, None);
        }
        match phase {
            Phase::Stopped => Self::of(State::Stopped, None),
            Phase::GaveUp(why) => Self::of(State::Failed, Some(why.clone())),
            Phase::Restarting(why) => {
                Self::of(State::Starting, Some(format!("Restarting after: {why}")))
            }
            Phase::Running { pid } => {
                let Some(status) = status.filter(|status| status.pid == *pid) else {
                    return Self::of(State::Starting, None);
                };
                let error = status.error.clone().filter(|error| !error.is_empty());
                let state = if status.connected {
                    State::Connected
                } else if error.is_some() {
                    State::Reconnecting
                } else {
                    State::Starting
                };
                Self {
                    state,
                    detail: if status.connected { None } else { error },
                    workers: status.workers,
                    installing: status
                        .clis
                        .iter()
                        .filter(|cli| cli.state == "installing")
                        .map(|cli| cli.name.clone())
                        .collect(),
                    failed: status
                        .clis
                        .iter()
                        .filter(|cli| cli.state == "failed")
                        .map(|cli| {
                            format!(
                                "{}: {}",
                                cli.name,
                                cli.error.as_deref().unwrap_or("the install failed")
                            )
                        })
                        .collect(),
                }
            }
        }
    }

    pub fn title(&self) -> &'static str {
        match self.state {
            State::NotPaired => "Not paired",
            State::Starting => "Starting…",
            State::Connected => "Connected",
            State::Reconnecting => "Offline, reconnecting…",
            State::Stopped => "Stopped",
            State::Failed => "Error",
        }
    }

    pub fn workers_line(&self) -> Option<String> {
        match self.state {
            State::Connected | State::Reconnecting => Some(if self.workers == 1 {
                "1 worker running".to_string()
            } else {
                format!("{} workers running", self.workers)
            }),
            _ => None,
        }
    }

    pub fn installing_line(&self) -> Option<String> {
        (!self.installing.is_empty()).then(|| format!("Downloading {}", self.installing.join(", ")))
    }

    /// Pairing is offered before the computer is paired and after the Node gave up, as on the Mac.
    pub fn can_pair(&self) -> bool {
        matches!(self.state, State::NotPaired | State::Failed)
    }

    pub fn can_stop(&self) -> bool {
        !matches!(
            self.state,
            State::NotPaired | State::Stopped | State::Failed
        )
    }

    pub fn can_start(&self) -> bool {
        matches!(self.state, State::Stopped | State::Failed)
    }
}

/// A line of the tray menu.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Row {
    /// Shown, not clickable.
    Text(String),
    Action {
        id: &'static str,
        title: &'static str,
    },
}

pub const PAIR_ID: &str = "node-pair";
pub const STOP_ID: &str = "node-stop";
pub const START_ID: &str = "node-start";
pub const MACHINES_ID: &str = "node-machines";

/// The longest line of text the menu shows; a longer error is cut, as the Mac's rows wrap at the menu's width.
const LINE: usize = 90;

fn line(text: &str) -> String {
    let text = text.trim().replace(['\r', '\n'], " ");
    if text.chars().count() <= LINE {
        return text;
    }
    let cut: String = text.chars().take(LINE - 1).collect();
    format!("{cut}…")
}

/// The Node's rows, first in the tray menu: its state, then the problems only when something is wrong, then what can
/// be done (the Mac app's `addNodeItems` and `menuNeedsUpdate`). `note` says a pairing under way or why the last one
/// failed.
pub fn rows(summary: &Summary, note: Option<&str>) -> Vec<Row> {
    let mut rows = vec![Row::Text(format!("Node: {}", summary.title()))];
    let lines = summary
        .detail
        .iter()
        .cloned()
        .chain(summary.workers_line())
        .chain(summary.installing_line())
        .chain(summary.failed.iter().cloned())
        .chain(note.map(str::to_string));
    rows.extend(lines.map(|text| Row::Text(line(&text))));
    if summary.can_pair() {
        rows.push(Row::Action {
            id: PAIR_ID,
            title: "Pair this computer…",
        });
    }
    if summary.can_stop() {
        rows.push(Row::Action {
            id: STOP_ID,
            title: "Stop the Node",
        });
    }
    if summary.can_start() {
        rows.push(Row::Action {
            id: START_ID,
            title: "Start the Node",
        });
    }
    if summary.state != State::NotPaired {
        rows.push(Row::Action {
            id: MACHINES_ID,
            title: "Machines…",
        });
    }
    rows
}

/// When the app starts its Node again after it ended by itself, as the Mac app does (`NodeRestartPolicy.swift`,
/// after OpenClaw's `MacNodeHostWorkerRetryPolicy.swift`): a delay that doubles from one second up to ten, and after
/// five ends in a row it gives up. A Node that ran for a minute before it ended starts the count again.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RestartPolicy {
    pub maximum_restarts: u32,
    pub initial_delay: Duration,
    pub maximum_delay: Duration,
    pub stable_after: Duration,
    exits: u32,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Decision {
    RestartAfter(Duration),
    GiveUp,
}

impl Default for RestartPolicy {
    fn default() -> Self {
        Self {
            maximum_restarts: 5,
            initial_delay: Duration::from_secs(1),
            maximum_delay: Duration::from_secs(10),
            stable_after: Duration::from_secs(60),
            exits: 0,
        }
    }
}

impl RestartPolicy {
    pub fn node_ended(&mut self, ran_for: Duration) -> Decision {
        if ran_for >= self.stable_after {
            self.exits = 0;
        }
        self.exits += 1;
        if self.exits > self.maximum_restarts {
            return Decision::GiveUp;
        }
        let mut delay = self.initial_delay;
        for _ in 1..self.exits {
            delay = (delay * 2).min(self.maximum_delay);
        }
        Decision::RestartAfter(delay)
    }

    /// The owner started or stopped the Node: the count starts again.
    pub fn reset(&mut self) {
        self.exits = 0;
    }
}

/// Why the Node ended: the line it said last on its way out (`hypomnema-node: …`, `cmd/hypomnema-node/main.go`).
pub fn last_error(log: &str) -> Option<String> {
    const PREFIX: &str = "hypomnema-node: ";
    log.lines()
        .rev()
        .find_map(|line| line.trim_end().strip_prefix(PREFIX).map(str::to_string))
}

/// The name a computer pairs under: its own, trimmed to what the control plane takes (64), as the Mac app names it.
pub fn node_name(computer: Option<&str>) -> String {
    let name = computer.map(str::trim).filter(|name| !name.is_empty());
    name.unwrap_or("Windows").chars().take(64).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn running(status: StatusFile) -> Summary {
        Summary::new(true, &Phase::Running { pid: 7 }, Some(&status))
    }

    #[test]
    fn a_computer_not_paired_offers_pairing_alone() {
        let summary = Summary::new(false, &Phase::Stopped, None);
        assert_eq!(
            rows(&summary, None),
            vec![
                Row::Text("Node: Not paired".into()),
                Row::Action {
                    id: PAIR_ID,
                    title: "Pair this computer…"
                }
            ]
        );
    }

    #[test]
    fn a_status_of_an_earlier_process_is_not_read() {
        let status = StatusFile {
            pid: 6,
            connected: true,
            ..Default::default()
        };
        let summary = Summary::new(true, &Phase::Running { pid: 7 }, Some(&status));
        assert_eq!(summary.state, State::Starting);
    }

    #[test]
    fn a_connected_node_says_its_workers_and_the_clis_it_downloads() {
        let summary = running(StatusFile {
            pid: 7,
            connected: true,
            workers: 2,
            clis: vec![
                Cli {
                    name: "codex".into(),
                    state: "installing".into(),
                    error: None,
                },
                Cli {
                    name: "omp".into(),
                    state: "ready".into(),
                    error: None,
                },
            ],
            ..Default::default()
        });
        assert_eq!(
            rows(&summary, None),
            vec![
                Row::Text("Node: Connected".into()),
                Row::Text("2 workers running".into()),
                Row::Text("Downloading codex".into()),
                Row::Action {
                    id: STOP_ID,
                    title: "Stop the Node"
                },
                Row::Action {
                    id: MACHINES_ID,
                    title: "Machines…"
                },
            ]
        );
    }

    #[test]
    fn an_offline_node_says_why_and_a_failed_cli_says_its_error() {
        let summary = running(StatusFile {
            pid: 7,
            connected: false,
            error: Some("dial tcp: connection refused".into()),
            workers: 1,
            clis: vec![Cli {
                name: "claude".into(),
                state: "failed".into(),
                error: Some("checksum mismatch".into()),
            }],
        });
        assert_eq!(summary.state, State::Reconnecting);
        let texts: Vec<_> = rows(&summary, None)
            .into_iter()
            .filter_map(|row| match row {
                Row::Text(text) => Some(text),
                Row::Action { .. } => None,
            })
            .collect();
        assert_eq!(
            texts,
            vec![
                "Node: Offline, reconnecting…",
                "dial tcp: connection refused",
                "1 worker running",
                "claude: checksum mismatch"
            ]
        );
    }

    #[test]
    fn a_node_that_gave_up_says_why_and_offers_start_and_pairing() {
        let summary = Summary::new(true, &Phase::GaveUp("decoding config.json".into()), None);
        let actions: Vec<_> = rows(&summary, None)
            .into_iter()
            .filter_map(|row| match row {
                Row::Action { id, .. } => Some(id),
                Row::Text(_) => None,
            })
            .collect();
        assert_eq!(summary.title(), "Error");
        assert_eq!(summary.detail.as_deref(), Some("decoding config.json"));
        assert_eq!(actions, vec![PAIR_ID, START_ID, MACHINES_ID]);
    }

    #[test]
    fn a_restarting_node_says_why_it_ended() {
        let summary = Summary::new(true, &Phase::Restarting("killed".into()), None);
        assert_eq!(summary.title(), "Starting…");
        assert_eq!(summary.detail.as_deref(), Some("Restarting after: killed"));
    }

    #[test]
    fn a_pairing_failure_and_a_long_error_are_one_short_line() {
        let summary = Summary::new(false, &Phase::Stopped, None);
        let long = format!("Pairing failed: {}", "x".repeat(200));
        let rows = rows(&summary, Some(&long));
        let Row::Text(text) = &rows[1] else {
            panic!("a text row")
        };
        assert!(text.starts_with("Pairing failed: x"));
        assert_eq!(text.chars().count(), LINE);
    }

    #[test]
    fn restarts_back_off_and_give_up_after_five_in_a_row() {
        let mut policy = RestartPolicy::default();
        let quick = Duration::from_secs(1);
        let delays: Vec<_> = (0..6).map(|_| policy.node_ended(quick)).collect();
        assert_eq!(
            delays,
            vec![
                Decision::RestartAfter(Duration::from_secs(1)),
                Decision::RestartAfter(Duration::from_secs(2)),
                Decision::RestartAfter(Duration::from_secs(4)),
                Decision::RestartAfter(Duration::from_secs(8)),
                Decision::RestartAfter(Duration::from_secs(10)),
                Decision::GiveUp,
            ]
        );
        policy.reset();
        assert_eq!(
            policy.node_ended(quick),
            Decision::RestartAfter(Duration::from_secs(1))
        );
        policy.node_ended(quick);
        assert_eq!(
            policy.node_ended(Duration::from_secs(60)),
            Decision::RestartAfter(Duration::from_secs(1)),
            "a node that ran a minute starts the count again"
        );
    }

    #[test]
    fn the_last_error_is_the_nodes_own_last_line() {
        let log = "time=1 level=INFO msg=hello\nhypomnema-node: first\nnoise\nhypomnema-node: decoding config.json\r\n";
        assert_eq!(last_error(log).as_deref(), Some("decoding config.json"));
        assert_eq!(last_error("nothing"), None);
    }

    #[test]
    fn the_status_file_the_node_writes_is_read() {
        let body = br#"{"pid":7,"connected":false,"error":"refused","workers":0,"clis":[{"name":"omp","state":"installing","wanted":"1.2"}],"updated_at":"2026-12-08T10:00:00.123Z"}"#;
        let status = StatusFile::parse(body).expect("parsed");
        assert_eq!(status.pid, 7);
        assert_eq!(status.clis[0].state, "installing");
    }

    #[test]
    fn the_node_is_named_after_the_computer() {
        assert_eq!(node_name(Some(" DESKTOP-1 ")), "DESKTOP-1");
        assert_eq!(node_name(Some("")), "Windows");
        assert_eq!(node_name(None), "Windows");
        assert_eq!(node_name(Some(&"a".repeat(80))).len(), 64);
    }
}
