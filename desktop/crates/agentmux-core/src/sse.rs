use serde::{Deserialize, Serialize};
use std::time::Duration;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SseFrame {
    pub event: String,
    pub data: String,
    pub id: Option<String>,
    pub retry_ms: Option<u64>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StateChangedEvent {
    pub node_key: String,
    #[serde(default)]
    pub tmux_session_id: String,
    #[serde(default)]
    pub av_session_id: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub project: String,
    #[serde(default)]
    pub profile_id: String,
    pub state: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub unread_done: bool,
    #[serde(default)]
    pub unread_count: usize,
    #[serde(default)]
    pub should_notify: bool,
    #[serde(default)]
    pub timestamp: String,
}

pub fn parse_state_changed(frame: &SseFrame) -> Result<Option<StateChangedEvent>, serde_json::Error> {
    if frame.event != "state_changed" {
        return Ok(None);
    }
    let event: StateChangedEvent = serde_json::from_str(&frame.data)?;
    Ok(Some(event))
}

#[derive(Debug, Default)]
pub struct SseParser {
    pending_utf8: Vec<u8>,
    line_buf: String,
    saw_cr: bool,
    event_name: Option<String>,
    data_lines: Vec<String>,
    last_id: Option<String>,
    has_id: bool,
    retry_ms: Option<u64>,
}

impl SseParser {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn push_bytes(&mut self, chunk: &[u8]) -> Vec<SseFrame> {
        if chunk.is_empty() {
            return Vec::new();
        }
        self.pending_utf8.extend_from_slice(chunk);

        let mut text = String::new();
        let mut offset = 0;
        while offset < self.pending_utf8.len() {
            match std::str::from_utf8(&self.pending_utf8[offset..]) {
                Ok(valid) => {
                    text.push_str(valid);
                    offset = self.pending_utf8.len();
                }
                Err(err) => {
                    let valid_up_to = err.valid_up_to();
                    if valid_up_to > 0 {
                        let valid = std::str::from_utf8(
                            &self.pending_utf8[offset..offset + valid_up_to],
                        )
                        .expect("valid_up_to slice must be valid UTF-8");
                        text.push_str(valid);
                        offset += valid_up_to;
                    }
                    match err.error_len() {
                        Some(bad_len) => {
                            text.push('\u{FFFD}');
                            offset += bad_len;
                        }
                        None => {
                            // Incomplete trailing multi-byte sequence; wait for next chunk.
                            break;
                        }
                    }
                }
            }
        }
        self.pending_utf8.drain(..offset);

        self.push_str(&text)
    }

    pub fn push_str(&mut self, input: &str) -> Vec<SseFrame> {
        let mut frames = Vec::new();
        for ch in input.chars() {
            if self.saw_cr {
                self.saw_cr = false;
                if ch == '\n' {
                    continue;
                }
            }

            match ch {
                '\r' => {
                    self.saw_cr = true;
                    let line = std::mem::take(&mut self.line_buf);
                    if let Some(frame) = self.process_line(&line) {
                        frames.push(frame);
                    }
                }
                '\n' => {
                    let line = std::mem::take(&mut self.line_buf);
                    if let Some(frame) = self.process_line(&line) {
                        frames.push(frame);
                    }
                }
                _ => {
                    // Strip UTF-8 BOM only at very beginning of an empty line buffer
                    if ch == '\u{FEFF}' && self.line_buf.is_empty() && self.data_lines.is_empty() && self.event_name.is_none() {
                        continue;
                    }
                    self.line_buf.push(ch);
                }
            }
        }
        frames
    }

    pub fn finish(&mut self) -> Option<SseFrame> {
        if !self.pending_utf8.is_empty() {
            let lossy = String::from_utf8_lossy(&self.pending_utf8).into_owned();
            self.pending_utf8.clear();
            let _ = self.push_str(&lossy);
        }
        if !self.line_buf.is_empty() {
            let line = std::mem::take(&mut self.line_buf);
            if let Some(frame) = self.process_line(&line) {
                return Some(frame);
            }
        }
        self.dispatch_frame()
    }

    fn process_line(&mut self, line: &str) -> Option<SseFrame> {
        if line.is_empty() {
            return self.dispatch_frame();
        }
        if line.starts_with(':') {
            return None;
        }

        let (field, value) = match line.split_once(':') {
            Some((f, rest)) => (f, rest.strip_prefix(' ').unwrap_or(rest)),
            None => (line, ""),
        };

        match field {
            "event" => {
                self.event_name = Some(value.to_string());
            }
            "data" => {
                self.data_lines.push(value.to_string());
            }
            "id" => {
                if !value.contains('\0') {
                    self.last_id = Some(value.to_string());
                    self.has_id = true;
                }
            }
            "retry" => {
                if !value.is_empty() && value.chars().all(|c| c.is_ascii_digit()) {
                    if let Ok(ms) = value.parse::<u64>() {
                        self.retry_ms = Some(ms);
                    }
                }
            }
            _ => {}
        }
        None
    }

    fn dispatch_frame(&mut self) -> Option<SseFrame> {
        let has_payload =
            !self.data_lines.is_empty() || self.event_name.is_some() || self.has_id || self.retry_ms.is_some();
        if !has_payload {
            return None;
        }

        let event = self
            .event_name
            .take()
            .unwrap_or_else(|| "message".to_string());
        let data = std::mem::take(&mut self.data_lines).join("\n");
        let id = if self.has_id {
            self.last_id.clone()
        } else {
            None
        };
        self.has_id = false;
        let retry_ms = self.retry_ms.take();

        if data.is_empty() && event == "message" && id.is_none() {
            return None;
        }

        Some(SseFrame {
            event,
            data,
            id,
            retry_ms,
        })
    }
}

#[derive(Debug, Clone)]
pub struct ReconnectBackoff {
    initial: Duration,
    max: Duration,
    current: Duration,
    attempts: u32,
}

impl Default for ReconnectBackoff {
    fn default() -> Self {
        Self::new(Duration::from_secs(1), Duration::from_secs(30))
    }
}

impl ReconnectBackoff {
    pub fn new(initial: Duration, max: Duration) -> Self {
        let initial = initial.max(Duration::from_millis(100));
        let max = max.max(initial);
        Self {
            initial,
            max,
            current: initial,
            attempts: 0,
        }
    }

    pub fn next_delay(&mut self) -> Duration {
        let delay = self.current.min(self.max);
        self.attempts = self.attempts.saturating_add(1);
        self.current = self.current.saturating_mul(2).min(self.max);
        delay
    }

    pub fn reset(&mut self) {
        self.current = self.initial;
        self.attempts = 0;
    }

    pub fn attempts(&self) -> u32 {
        self.attempts
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_multiline_data_and_crlf_and_comments() {
        let mut parser = SseParser::new();
        let raw = concat!(
            ": keep-alive comment\r\n",
            "id: 42\r\n",
            "event: state_changed\r\n",
            "data: {\"node_key\":\"av:1\",",
            "\r\n",
            "data: \"state\":\"waiting_input\"}\r\n",
            "\r\n"
        );
        let frames = parser.push_str(raw);
        assert_eq!(frames.len(), 1);
        assert_eq!(frames[0].event, "state_changed");
        assert_eq!(frames[0].id.as_deref(), Some("42"));
        assert_eq!(
            frames[0].data,
            "{\"node_key\":\"av:1\",\n\"state\":\"waiting_input\"}"
        );
    }

    #[test]
    fn handles_chunked_multibyte_utf8_boundaries() {
        let mut parser = SseParser::new();
        let payload = "event: state_changed\ndata: {\"node_key\":\"tmux:$1:1\",\"state\":\"waiting_input\",\"title\":\"中文标题 🚀\",\"should_notify\":true}\n\n";
        let bytes = payload.as_bytes();
        let mut collected = Vec::new();
        // Feed 3 bytes at a time to split multi-byte UTF-8 characters across chunks.
        for chunk in bytes.chunks(3) {
            collected.extend(parser.push_bytes(chunk));
        }
        assert_eq!(collected.len(), 1);
        let ev = parse_state_changed(&collected[0]).unwrap().unwrap();
        assert_eq!(ev.title, "中文标题 🚀");
        assert_eq!(ev.state, "waiting_input");
        assert!(ev.should_notify);
    }

    #[test]
    fn ignores_non_state_changed_frames() {
        let mut parser = SseParser::new();
        let frames = parser.push_str("event: heartbeat\ndata: {\"ts\":\"2026-12-11T00:00:00Z\"}\n\n");
        assert_eq!(frames.len(), 1);
        assert!(parse_state_changed(&frames[0]).unwrap().is_none());
    }

    #[test]
    fn reconnect_backoff_doubles_and_caps_at_30s() {
        let mut backoff = ReconnectBackoff::default();
        assert_eq!(backoff.next_delay(), Duration::from_secs(1));
        assert_eq!(backoff.next_delay(), Duration::from_secs(2));
        assert_eq!(backoff.next_delay(), Duration::from_secs(4));
        assert_eq!(backoff.next_delay(), Duration::from_secs(8));
        assert_eq!(backoff.next_delay(), Duration::from_secs(16));
        assert_eq!(backoff.next_delay(), Duration::from_secs(30));
        assert_eq!(backoff.next_delay(), Duration::from_secs(30));
        assert_eq!(backoff.attempts(), 7);

        backoff.reset();
        assert_eq!(backoff.attempts(), 0);
        assert_eq!(backoff.next_delay(), Duration::from_secs(1));
    }

    #[test]
    fn handles_one_byte_utf8_and_split_crlf_and_bom() {
        let mut parser = SseParser::new();
        let payload = "\u{FEFF}event: state_changed\r\ndata: {\"node_key\":\"tmux:$1:1\",\"state\":\"done\",\"title\":\"测试🚀\",\"should_notify\":true}\r\n\r\n";
        let mut collected = Vec::new();
        for b in payload.as_bytes() {
            collected.extend(parser.push_bytes(&[*b]));
        }
        assert_eq!(collected.len(), 1);
        let ev = parse_state_changed(&collected[0]).unwrap().unwrap();
        assert_eq!(ev.title, "测试🚀");
        assert_eq!(ev.state, "done");
    }
}
