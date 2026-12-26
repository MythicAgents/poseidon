+++
title = "shell"
chapter = false
weight = 125
hidden = false
+++

## Summary
Execute a shell command with `/bin/bash`, or with `/bin/sh` if the host has no bash. The command is passed to the shell on stdin.
  
- Needs Admin: False  
- Version: 1  
- Author: @xorrior  

### Arguments

## Usage

```
shell [command]
```

## MITRE ATT&CK Mapping

- T1059  
## Detailed Summary

Execute a shell command. Use `shell_config` to pick another shell, such as `/bin/zsh`.

The task ends in an error if the shell cannot start or the command exits with a status other than 0. Its output is kept.