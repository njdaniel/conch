// Puts the stand-in voice helper (tests/fixtures/fake-helper.ts, with the
// scenario of a Scratch) into a private copy of the packaged app, under the
// one name main runs there. Input: the scratch directory whose helper() was
// called, and the copy's directory. It changes nothing but the copy.
import { execFileSync } from 'node:child_process';
import { cpSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { FAKE_HELPER, type Scratch } from '../unit/voice-support.ts';
import { windows } from './launch.ts';

export function installStandIn(files: Scratch, appDir: string): void {
  if (!windows) {
    cpSync(join(files.resources, 'conch-voice'), join(appDir, 'resources', 'conch-voice'));
    return;
  }
  // Main runs only a conch-voice.exe there (main/voice/spawn.ts), which a
  // script cannot be. The smallest program that does what the shell script
  // does on Linux, built with the Go that the disposable conchd is built with.
  const source = join(files.root, 'stand-in.go');
  writeFileSync(source, program(process.execPath, [FAKE_HELPER, join(files.root, 'scenario.json')]));
  execFileSync('go', ['build', '-o', join(appDir, 'resources', 'conch-voice.exe'), source], { cwd: files.root, stdio: 'inherit' });
}

// The source of a program that runs file with first, then its own arguments,
// on its own standard streams, and ends with its status.
export function program(file: string, first: readonly string[]): string {
  return `package main

import (
	"errors"
	"os"
	"os/exec"
)

func main() {
	child := exec.Command(${JSON.stringify(file)}, append([]string{${first.map((a) => JSON.stringify(a)).join(', ')}}, os.Args[1:]...)...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := child.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		os.Exit(1)
	}
}
`;
}
