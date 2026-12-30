use std::path::Path;
use std::process::Command;

use serde_json::Value;

/// Node removal tests need a private server with no host sound sockets mounted.
pub fn require_private_pipewire() {
    assert!(
        Path::new("/.dockerenv").is_file()
            && std::env::var("CONCH_TEST_PRIVATE_PIPEWIRE").as_deref() == Ok("1"),
        "run this test only in a Docker container with its own PipeWire server"
    );
}

pub struct Node {
    id: u64,
    pub serial: u64,
    pub client: u64,
}

/// Finds a single node by name and target, owned by this process.
pub fn own_node(name: &str, target: &str) -> Option<Node> {
    let dump = Command::new("pw-dump").output().expect("pw-dump");
    assert!(dump.status.success());
    let graph: Vec<Value> = serde_json::from_slice(&dump.stdout).unwrap();
    let pid = u64::from(std::process::id());
    let mut nodes = graph.iter().filter_map(|item| {
        if item["type"] != "PipeWire:Interface:Node" {
            return None;
        }
        let props = &item["info"]["props"];
        let object = &props["target.object"];
        if props["node.name"] != name
            || !(object == target || object.as_u64().is_some_and(|n| n.to_string() == target))
        {
            return None;
        }
        let client = props["client.id"].as_u64()?;
        graph.iter().find(|entry| {
            entry["type"] == "PipeWire:Interface:Client"
                && entry["id"] == client
                && entry["info"]["props"]["pipewire.sec.pid"] == pid
        })?;
        Some(Node {
            id: item["id"].as_u64()?,
            serial: props["object.serial"].as_u64()?,
            client,
        })
    });
    let node = nodes.next();
    assert!(nodes.next().is_none(), "more than one {name} for {target}");
    node
}

impl Node {
    pub fn destroy(&self) {
        require_private_pipewire();
        let out = Command::new("pw-cli")
            .args(["destroy", &self.id.to_string()])
            .output()
            .expect("pw-cli");
        assert!(out.status.success());
    }
}
