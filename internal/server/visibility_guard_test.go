package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestMessageReadsStayInTheVisibilityFunction is the structural half of the
// "one visibility function" rule (issue #116, ADR-005). A scoped message leaks
// the moment any code reads messages without going through
// store.ListVisibleMessages, so this fails when non-test code outside the
// store:
//
//   - imports database/sql or the SQLite driver (the only other way to read the
//     messages table),
//   - names the messages or message_recipients table in a string,
//   - calls a message-listing or message-counting method on anything but
//     ListVisibleMessages, or
//   - calls ListVisibleMessages with a reader that is not one of
//     store.ChannelWideOnly, the request-derived constructor readerFor, or the
//     MCP scope's reader() (the authenticated agent; pinned by
//     TestAgentScopeReaderIsTheAuthenticatedAgent).
//
// Tests are exempt: they read the log to assert on it.
func TestMessageReadsStayInTheVisibilityFunction(t *testing.T) {
	roots := []string{".", "../../cmd"}
	fset := token.NewFileSet()
	checked := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// The store is where messages are read; it has its own guard.
				if filepath.ToSlash(path) == "store" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				return err
			}
			checked++
			checkMessageReads(t, fset, path, file)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 10 {
		t.Fatalf("only %d source files were checked; the walk is not finding the server", checked)
	}
}

func checkMessageReads(t *testing.T, fset *token.FileSet, path string, file *ast.File) {
	t.Helper()
	// A reader is who the visibility function answers for, so only the two
	// constructors may build one: readerFor (the request's caller) and the
	// MCP scope's reader() (the authenticated agent). Each is pinned by its
	// own test. Anything else that assembles a store.Reader could name any
	// principal.
	// Keyed by the function as written: its receiver type, a dot, its name.
	readerBuilders := map[string]string{"readerFor": "messages.go", "*agentScope.reader": "authz.go"}
	for _, decl := range file.Decls {
		within := ""
		if fn, ok := decl.(*ast.FuncDecl); ok {
			within = fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				within = types.ExprString(fn.Recv.List[0].Type) + "." + within
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || lit.Type == nil || types.ExprString(lit.Type) != "store.Reader" {
				return true
			}
			if readerBuilders[within] != filepath.Base(path) || within == "" {
				t.Errorf("%s: %s builds a store.Reader outside readerFor and the agent scope's reader()", path, fset.Position(lit.Pos()))
			}
			return true
		})
	}
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		if p == "database/sql" || strings.HasPrefix(p, "modernc.org/sqlite") {
			t.Errorf("%s imports %s; messages must be read through the store's visibility function", path, p)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				lit := strings.ToLower(x.Value)
				for _, table := range []string{"from messages", "join messages", "message_recipients", "into messages", "messages_fts"} {
					if strings.Contains(lit, table) {
						t.Errorf("%s: %s names a message table in a string", path, fset.Position(x.Pos()))
					}
				}
			}
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name := sel.Sel.Name
			// The pending-notification feed (issue #1713) reads messages
			// across channels and has no channel argument, so it is held to
			// the reader rule on its own: the reader, its second argument,
			// is the request's readerFor(r, version), as for every other
			// message read, and never ChannelWideOnly or a hand-built value.
			if recv := types.ExprString(sel.X); (name == "ListPendingNotifications" || name == "ListPendingNotificationsV2") && (recv == "store" || strings.HasSuffix(recv, ".store")) {
				if len(x.Args) < 2 || !strings.HasPrefix(types.ExprString(x.Args[1]), "readerFor(") {
					t.Errorf("%s: %s calls %s with a reader that is not readerFor(r, version)", path, fset.Position(x.Pos()), name)
				}
				return true
			}
			// The post-time wake query (issue #1715) reads a message body and
			// decides, for other people, who may be told of it. It has no
			// reader argument, because it asks for every registered principal
			// in turn, each under their own scoped reader inside the store. It
			// is therefore held to the one caller that may use it: the push
			// sender's source, which hands the answer to the sender and to
			// nothing else.
			// The bot read contract's reads (issue #2926) take no reader:
			// each decides, inside the store, as the bot and against its own
			// gate (server-chatbots.md §2.2). They are held to the two files
			// that serve a profiled bot.
			if recv := types.ExprString(sel.X); recv == "store" || strings.HasSuffix(recv, ".store") {
				switch name {
				case "BotFrame", "BotSweep", "BotContext", "InsertBotReply", "BotTail":
					if base := filepath.Base(path); base != "bot_contract.go" && base != "bot_ws.go" {
						t.Errorf("%s: %s calls %s outside bot_contract.go and bot_ws.go", path, fset.Position(x.Pos()), name)
					}
					return true
				}
			}
			if name == "PushTargets" || name == "DMPushTargets" {
				if filepath.Base(path) != "push_send.go" {
					t.Errorf("%s: %s calls PushTargets; only the push sender's source (push_send.go) may", path, fset.Position(x.Pos()))
				}
				return true
			}
			// Any store method that mentions messages must be one of the
			// known ones. A heuristic on the method's prefix alone would miss
			// a read named, say, MessagesSince or LastMessage.
			if recv := types.ExprString(sel.X); (recv == "store" || strings.HasSuffix(recv, ".store")) && strings.Contains(name, "Message") {
				switch name {
				case "DMMessageFrameRecipients":
					// The store applies pair visibility and current live access.
					if filepath.Base(path) != "dm_sync.go" {
						t.Errorf("%s: %s calls %s outside the DM publisher", path, fset.Position(x.Pos()), name)
					}
					return true
				case "ListDMMessagesPage", "SearchDMMessages", "InsertDMMessageFromCredential", "EditDMMessageFromCredential", "RemoveDMMessageFromCredential":
					// These store methods apply pair visibility through dmViewTx.
					// TestDMMessageRouteAccess and TestDMSearchAnswersAsTheList
					// exercise the request's caller and credential on each of the
					// DM message routes.
					if filepath.Base(path) != "dm_messages.go" {
						t.Errorf("%s: %s calls %s outside the DM message handlers", path, fset.Position(x.Pos()), name)
					}
					return true
				// SearchVisibleMessages (issue #22) is the other visibility
				// function; it is held to the same reader rule below.
				// ListThreadMessages, ReplyRootMessage and InsertReplyMessage
				// (issue #25) ask the visibility question about a thread's root
				// and are held to the same reader rule below.
				// JoinedVisibleMessage and JoinedUnreadMessages (issue #3801) ask
				// it for many readers in one read, each caller with its own
				// reader, and are held to the same reader rule below.
				// The count functions are the unread counts: the same condition,
				// in the same statement, held to the same reader rule below.
				// EditOwnMessage and OwnMessageRevisions (issue #845) select the
				// reader's own message by the same condition and are held to
				// the same reader rule below. RemoveMessage (issue #852) finds the
				// message to remove by the same condition and is held to it too.
				// RemoveOwnMessage (#1828) uses that same transactional visibility rule.
				// InsertMessageWithUploads (issue #1798) is InsertMessageV1 with
				// the message's files recorded in the same transaction: an
				// insert, which reads no message.
				case "ListVisibleMessages", "ListVisibleMessagesPage", "SearchVisibleMessages", "CountVisibleMessagesAfter", "CountVisibleUnreadMessagesAfter", "ListThreadMessages", "ReplyRootMessage", "InsertReplyMessage",
					"JoinedVisibleMessage", "JoinedUnreadMessages",
					"InsertMessage", "InsertMessageV1", "InsertMessageWithUploads", "InsertScopedMessage", "EditOwnMessage", "OwnMessageRevisions", "RemoveMessage", "RemoveOwnMessage":
				default:
					t.Errorf("%s: %s calls the store's %s; server code may only use the visibility functions and the inserts", path, fset.Position(x.Pos()), name)
					return true
				}
			}
			takesReader := name == "ReplyRootMessage" || name == "InsertReplyMessage" || name == "ListThreadMessages" ||
				name == "EditOwnMessage" || name == "OwnMessageRevisions" || name == "RemoveMessage" || name == "RemoveOwnMessage" ||
				name == "JoinedVisibleMessage" || name == "JoinedUnreadMessages"
			listsMessages := takesReader || strings.Contains(name, "Message") &&
				(strings.HasPrefix(name, "List") || strings.HasPrefix(name, "Read") || strings.HasPrefix(name, "Get") ||
					strings.HasPrefix(name, "Fetch") || strings.HasPrefix(name, "Query") || strings.HasPrefix(name, "Search") ||
					strings.HasPrefix(name, "Since") || strings.HasPrefix(name, "Recent") ||
					// A count includes scoped messages, so serving one would tell a
					// reader that messages exist which they cannot see.
					strings.HasPrefix(name, "Count"))
			if !listsMessages {
				return true
			}
			if name != "ListVisibleMessages" && name != "ListVisibleMessagesPage" && name != "SearchVisibleMessages" && name != "CountVisibleMessagesAfter" && name != "CountVisibleUnreadMessagesAfter" && !takesReader {
				// The Client types in internal/cli list over HTTP; nothing under
				// the walked roots has such a method, so any other is a store read.
				t.Errorf("%s: %s calls %s; use ListVisibleMessages so the audience filter applies", path, fset.Position(x.Pos()), name)
				return true
			}
			if len(x.Args) < 3 {
				t.Errorf("%s: %s calls ListVisibleMessages with the wrong arguments", path, fset.Position(x.Pos()))
				return true
			}
			switch reader := types.ExprString(x.Args[2]); {
			case reader == "store.ChannelWideOnly", strings.HasPrefix(reader, "readerFor("):
			case reader == "g.scope.reader()" && filepath.Base(path) == "authz.go":
			default:
				t.Errorf("%s: %s passes reader %q to ListVisibleMessages; use readerFor(r, version), the agent scope's reader(), or store.ChannelWideOnly", path, fset.Position(x.Pos()), reader)
			}
		}
		return true
	})
}
