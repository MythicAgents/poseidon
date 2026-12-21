+++
title = "netstat"
chapter = false
weight = 105
hidden = false
+++

## Summary

List all TCP and UDP network connections and listening sockets with numeric addresses and owning processes on Linux hosts.

- Needs Admin: False
- Version: 1
- Author: @ice-wzl

### Arguments

None.

## Usage

```
netstat
```

## MITRE ATT&CK Mapping

- T1049

## Detailed Summary

This command natively reads `/proc/net/tcp`, `/proc/net/tcp6`, `/proc/net/udp`, and `/proc/net/udp6`, then correlates socket inodes with `/proc/<pid>/fd`. It does not invoke a shell or require `netstat`, `ss`, or another utility on the target. Process information may be limited when the agent does not have sufficient privileges.
