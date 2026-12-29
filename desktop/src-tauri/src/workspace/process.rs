//! Private JSON-lines transport. Only the native host constructs commands.
use std::process::{Command, Stdio};
use std::time::Duration;
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::process::{Child, ChildStdout};
use tokio::time::timeout;

#[cfg(test)]
mod tests;
#[cfg(windows)]
mod windows;

pub(super) const MAX_FRAME: usize = 1024 * 1024;

pub(super) struct Process {
    child: Child,
    #[cfg(windows)]
    job: crate::setup_job::SetupJob,
    stdout: BufReader<ChildStdout>,
    partial: Vec<u8>,
}

fn valid(frame: &[u8]) -> bool {
    frame.len() <= MAX_FRAME
        && !frame.contains(&b'\n')
        && matches!(
            serde_json::from_slice(frame),
            Ok(serde_json::Value::Object(_))
        )
}

impl Process {
    pub(super) async fn spawn(command: Command) -> Result<Self, ()> {
        let mut command = tokio::process::Command::from(command);
        command
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .kill_on_drop(true);
        #[cfg(unix)]
        command.process_group(0);
        #[cfg(windows)]
        windows::suspend(&mut command);
        let mut child = command.spawn().map_err(|_| ())?;
        #[cfg(windows)]
        let job = match windows::attach(&child) {
            Ok(job) => job,
            Err(()) => {
                let _ = child.kill().await;
                return Err(());
            }
        };
        let stdout = BufReader::new(child.stdout.take().ok_or(())?);
        Ok(Self {
            child,
            #[cfg(windows)]
            job,
            stdout,
            partial: Vec::new(),
        })
    }

    pub(super) async fn send(&mut self, frame: &[u8]) -> Result<(), ()> {
        if !valid(frame) {
            return Err(());
        }
        // A cancelled or failed write may have sent a prefix. Leave stdin
        // closed in that case so a later turn cannot complete that prefix.
        let mut stdin = self.child.stdin.take().ok_or(())?;
        timeout(Duration::from_secs(3), async {
            stdin.write_all(frame).await?;
            stdin.write_all(b"\n").await?;
            stdin.flush().await
        })
        .await
        .map_err(|_| ())?
        .map_err(|_| ())?;
        self.child.stdin = Some(stdin);
        Ok(())
    }

    // Keep partial frames on the transport across select! cancellations.
    // EOF, truncation and protocol violations are terminal errors.
    pub(super) async fn read(&mut self) -> Result<Vec<u8>, ()> {
        loop {
            let bytes = self.stdout.fill_buf().await.map_err(|_| ())?;
            if bytes.is_empty() {
                return Err(());
            }
            let end = bytes.iter().position(|&b| b == b'\n');
            let n = end.unwrap_or(bytes.len());
            if self.partial.len() + n > MAX_FRAME {
                return Err(());
            }
            self.partial.extend_from_slice(&bytes[..n]);
            self.stdout.consume(n + usize::from(end.is_some()));
            if end.is_some() {
                let mut frame = std::mem::take(&mut self.partial);
                if frame.last() == Some(&b'\r') {
                    frame.pop();
                }
                return valid(&frame).then_some(frame).ok_or(());
            }
        }
    }

    // One-shot help and account queries can span lines. Bound output before
    // parsing and discard errors without logging provider or account data.
    async fn bounded_output(&mut self) -> Result<zeroize::Zeroizing<Vec<u8>>, ()> {
        use tokio::io::AsyncReadExt;
        let mut bytes = zeroize::Zeroizing::new(Vec::new());
        (&mut self.stdout)
            .take(65537)
            .read_to_end(&mut bytes)
            .await
            .map_err(|_| ())?;
        if bytes.len() > 65536 {
            return Err(());
        }
        Ok(bytes)
    }

    pub(super) async fn status_document(&mut self) -> Result<serde_json::Value, ()> {
        serde_json::from_slice(&self.bounded_output().await?).map_err(|_| ())
    }

    pub(super) async fn help_output(command: Command) -> Result<zeroize::Zeroizing<Vec<u8>>, ()> {
        let mut process = Self::spawn(command).await?;
        process.child.stdin.take();
        let result = timeout(Duration::from_secs(4), async {
            let bytes = process.bounded_output().await?;
            let status = process.child.wait().await.map_err(|_| ())?;
            status.success().then_some(bytes).ok_or(())
        })
        .await;
        process.stop().await;
        result.map_err(|_| ())?
    }

    // Text printed between two marks. Stop at the second one: a program the
    // shell profile started can hold the output open long after the answer.
    pub(super) async fn marked_output(command: Command, mark: &str) -> Result<String, ()> {
        let mut process = Self::spawn(command).await?;
        process.child.stdin.take();
        // Callers allow 12 seconds for every check together.
        let result = timeout(Duration::from_secs(4), async {
            let mut seen = Vec::new();
            loop {
                let bytes = process.stdout.fill_buf().await.map_err(|_| ())?;
                if bytes.is_empty() || seen.len() + bytes.len() > 65536 {
                    return Err(());
                }
                let n = bytes.len();
                seen.extend_from_slice(bytes);
                process.stdout.consume(n);
                let text = String::from_utf8_lossy(&seen);
                let mut parts = text.split(mark);
                if let (Some(_), Some(found), Some(_)) = (parts.next(), parts.next(), parts.next())
                {
                    return Ok(found.trim().to_owned());
                }
            }
        })
        .await;
        process.stop().await;
        result.map_err(|_| ())?
    }

    fn terminate(&mut self) {
        #[cfg(unix)]
        if let Some(pid) = self.child.id() {
            // SAFETY: the unreaped group leader pins this process group ID.
            unsafe { libc::killpg(pid as libc::pid_t, libc::SIGKILL) };
        }
        #[cfg(windows)]
        self.job.stop();
        let _ = self.child.start_kill();
    }

    pub(super) async fn stop(&mut self) {
        self.terminate();
        let _ = timeout(Duration::from_secs(3), self.child.wait()).await;
    }
}

impl Drop for Process {
    fn drop(&mut self) {
        self.terminate();
    }
}
