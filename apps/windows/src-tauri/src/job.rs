//! The Job Object the app runs its Node in (issue #2365), after OpenClaw's Tauri app
//! (`apps/linux/src-tauri/src/desktop_node_process.rs:20-44,255-279,311-332`): the Node is started suspended,
//! admitted to the Job before any of its code runs, then resumed, and the Job kills what is in it when its last
//! handle closes, so nothing the app started outlives the app, even when the app crashes.
//!
//! Unlike OpenClaw's, one Job holds every Node the app starts while it runs, and it allows no breakaway: the Node's
//! worker shims cannot leave it (`internal/node/shim/proc_windows.go`, `startDetached`, falls back to staying in), so
//! a shim outlives the Node that started it while the app runs, and the next Node takes its worker back
//! (`internal/node/update.go:18-30`), and every shim, with the worker Job each nests in it, ends when the app quits
//! (the Codex review's P1-3 on #2266).

use std::ffi::c_void;
use std::mem::{size_of, size_of_val};
use std::os::windows::io::AsRawHandle;
use std::process::Child;
use windows::Win32::Foundation::{CloseHandle, HANDLE};
use windows::Win32::System::Diagnostics::ToolHelp::{
    CreateToolhelp32Snapshot, Thread32First, Thread32Next, TH32CS_SNAPTHREAD, THREADENTRY32,
};
use windows::Win32::System::JobObjects::{
    AssignProcessToJobObject, CreateJobObjectW, JobObjectBasicAccountingInformation,
    JobObjectExtendedLimitInformation, QueryInformationJobObject, SetInformationJobObject,
    TerminateJobObject, JOBOBJECT_BASIC_ACCOUNTING_INFORMATION,
    JOBOBJECT_EXTENDED_LIMIT_INFORMATION, JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
};
use windows::Win32::System::Threading::{OpenThread, ResumeThread, THREAD_SUSPEND_RESUME};

/// CREATE_SUSPENDED, so the Node is in the Job before it runs, and CREATE_NO_WINDOW, so the console program opens
/// no window (OpenClaw `desktop_node_process.rs:34`).
pub const CREATION_FLAGS: u32 = 0x0000_0004 | 0x0800_0000;

pub struct Job(HANDLE);

// The handle is a kernel object's, usable from any thread.
unsafe impl Send for Job {}
unsafe impl Sync for Job {}

impl Job {
    pub fn new() -> Result<Self, String> {
        let job = Self(
            unsafe { CreateJobObjectW(None, windows::core::PCWSTR::null()) }
                .map_err(|error| format!("Could not make the Node's Job Object: {error}"))?,
        );
        let mut info = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        info.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        unsafe {
            SetInformationJobObject(
                job.0,
                JobObjectExtendedLimitInformation,
                &info as *const _ as *const c_void,
                size_of_val(&info) as u32,
            )
        }
        .map_err(|error| format!("Could not set up the Node's Job Object: {error}"))?;
        Ok(job)
    }

    /// Puts a child started with CREATION_FLAGS in the Job and lets it run.
    pub fn admit_and_resume(&self, child: &Child) -> Result<(), String> {
        let handle = HANDLE(child.as_raw_handle());
        unsafe { AssignProcessToJobObject(self.0, handle) }
            .map_err(|error| format!("Could not put the Node in its Job Object: {error}"))?;
        let snapshot = unsafe { CreateToolhelp32Snapshot(TH32CS_SNAPTHREAD, 0) }
            .map_err(|error| format!("Could not find the Node's first thread: {error}"))?;
        let mut entry = THREADENTRY32 {
            dwSize: size_of::<THREADENTRY32>() as u32,
            ..Default::default()
        };
        let mut threads = Vec::new();
        let mut next = unsafe { Thread32First(snapshot, &mut entry) };
        while next.is_ok() {
            if entry.th32OwnerProcessID == child.id() {
                threads.push(entry.th32ThreadID);
            }
            next = unsafe { Thread32Next(snapshot, &mut entry) };
        }
        let _ = unsafe { CloseHandle(snapshot) };
        if threads.len() != 1 {
            return Err("Could not find the Node's first thread.".into());
        }
        let thread = unsafe { OpenThread(THREAD_SUSPEND_RESUME, false, threads[0]) }
            .map_err(|error| format!("Could not open the Node's first thread: {error}"))?;
        let resumed = unsafe { ResumeThread(thread) };
        let _ = unsafe { CloseHandle(thread) };
        if resumed == u32::MAX {
            return Err("Could not start the Node after putting it in its Job Object.".into());
        }
        Ok(())
    }

    /// Ends every process in the Job: the Node, its shims and their workers.
    pub fn terminate(&self) -> Result<(), String> {
        unsafe { TerminateJobObject(self.0, 1) }
            .map_err(|error| format!("Could not stop the Node's processes: {error}"))
    }

    pub fn processes(&self) -> Result<u32, String> {
        let mut info = JOBOBJECT_BASIC_ACCOUNTING_INFORMATION::default();
        unsafe {
            QueryInformationJobObject(
                Some(self.0),
                JobObjectBasicAccountingInformation,
                &mut info as *mut _ as *mut c_void,
                size_of_val(&info) as u32,
                None,
            )
        }
        .map_err(|error| format!("Could not count the Node's processes: {error}"))?;
        Ok(info.ActiveProcesses)
    }

    #[cfg(test)]
    fn limits(&self) -> u32 {
        let mut info = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        unsafe {
            QueryInformationJobObject(
                Some(self.0),
                JobObjectExtendedLimitInformation,
                &mut info as *mut _ as *mut c_void,
                size_of_val(&info) as u32,
                None,
            )
        }
        .unwrap();
        info.BasicLimitInformation.LimitFlags.0
    }
}

impl Drop for Job {
    fn drop(&mut self) {
        let _ = unsafe { CloseHandle(self.0) };
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::windows::process::CommandExt;
    use std::process::Command;
    use std::thread;
    use std::time::{Duration, Instant};
    use windows::Win32::Foundation::STILL_ACTIVE;
    use windows::Win32::System::Diagnostics::ToolHelp::{
        CreateToolhelp32Snapshot, Process32FirstW, Process32NextW, PROCESSENTRY32W,
        TH32CS_SNAPPROCESS,
    };
    use windows::Win32::System::JobObjects::JOB_OBJECT_LIMIT_BREAKAWAY_OK;
    use windows::Win32::System::Threading::{
        GetExitCodeProcess, OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION,
    };

    fn child_named(parent: u32, name: &str) -> Option<u32> {
        let snapshot = unsafe { CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0) }.unwrap();
        let mut entry = PROCESSENTRY32W {
            dwSize: size_of::<PROCESSENTRY32W>() as u32,
            ..Default::default()
        };
        let mut next = unsafe { Process32FirstW(snapshot, &mut entry) };
        let mut found = None;
        while next.is_ok() {
            let length = entry
                .szExeFile
                .iter()
                .position(|unit| *unit == 0)
                .unwrap_or(entry.szExeFile.len());
            if entry.th32ParentProcessID == parent
                && String::from_utf16_lossy(&entry.szExeFile[..length]).eq_ignore_ascii_case(name)
            {
                found = Some(entry.th32ProcessID);
                break;
            }
            next = unsafe { Process32NextW(snapshot, &mut entry) };
        }
        unsafe { CloseHandle(snapshot) }.unwrap();
        found
    }

    fn alive(handle: HANDLE) -> bool {
        let mut code = 0;
        unsafe { GetExitCodeProcess(handle, &mut code) }.unwrap();
        code == STILL_ACTIVE.0 as u32
    }

    // The Job lets no process leave it, so a shim the Node starts stays in it: it falls back from
    // CREATE_BREAKAWAY_FROM_JOB, as TestTheShimLeavesTheNodesJobWhenItMay ("the job refuses it") shows on the
    // node's side, and ends with the app.
    #[test]
    fn the_job_kills_on_close_and_allows_no_breakaway() {
        let job = Job::new().unwrap();
        let limits = job.limits();
        assert_ne!(limits & JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.0, 0);
        assert_eq!(limits & JOB_OBJECT_LIMIT_BREAKAWAY_OK.0, 0);
    }

    // Scenario (issue #2365, the Codex review's P1-3 on #2266): a process the Node started (here cmd's ping, as a
    // shim) outlives the Node ending while the app runs, and ends when the app quits and ends the Job.
    #[test]
    fn what_the_node_started_outlives_it_and_ends_with_the_app() {
        let job = Job::new().unwrap();
        let mut command = Command::new("cmd.exe");
        command
            .args(["/d", "/s", "/c", "ping.exe -n 120 127.0.0.1 >nul"])
            .creation_flags(CREATION_FLAGS);
        let mut node = command.spawn().unwrap();
        job.admit_and_resume(&node).unwrap();
        let deadline = Instant::now() + Duration::from_secs(10);
        let shim = loop {
            if let Some(pid) = child_named(node.id(), "ping.exe") {
                break pid;
            }
            assert!(Instant::now() < deadline, "cmd did not start ping");
            thread::sleep(Duration::from_millis(25));
        };
        let handle =
            unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, false, shim) }.unwrap();
        // cmd, ping, and the conhost Windows gives a console program are all in the Job.
        let started = job.processes().unwrap();
        assert!(started >= 2, "{started} processes in the Job");

        node.kill().unwrap();
        node.wait().unwrap();
        thread::sleep(Duration::from_millis(500));
        assert!(alive(handle), "the shim outlives the Node");
        assert!(job.processes().unwrap() < started);

        job.terminate().unwrap();
        let deadline = Instant::now() + Duration::from_secs(10);
        while job.processes().unwrap() > 0 {
            assert!(Instant::now() < deadline, "the Job did not empty");
            thread::sleep(Duration::from_millis(25));
        }
        assert!(!alive(handle), "the shim ended with the app");
        let _ = unsafe { CloseHandle(handle) };
    }
}
