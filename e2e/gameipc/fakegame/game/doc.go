// Package game is the fake game without Windows: how it attaches, makes a call,
// queues a message and asks a question (spec-fake-game, sections 2 to 6), how a
// test stops it between two steps, its commands and its records (section 10).
//
// Everything that needs Windows goes through System, so the steps can be tested
// on Linux against a simulation. That doesn't replace the H tests.
//
// Run starts three threads of work:
//
//   - the call thread, locked to one thread of the operating system for as long
//     as it lives. It alone attaches, takes the lock, reads and writes the
//     memory, and waits for answers;
//   - the reader of the commands, which never touches the memory;
//   - the writer of the records, so that writing never lengthens a hold.
package game
