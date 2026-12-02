package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func TestAdminRecoveryApprovalChain(t *testing.T) {
	for _, front := range []doorFront{restDoor, mcpDoor} {
		t.Run(front.name, func(t *testing.T) {
			ctx := context.Background()
			d := newDoorFixture(t, schema.PermManageMembers)
			delegate, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "restricted-operator")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, delegate.ID, store.RoleOperator, nil); err != nil {
				t.Fatal(err)
			}
			_, delegateToken := mustCredential(t, d.authFixture, delegate.ID, nil)
			yes := true
			if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, delegate.ID, 0, &yes); err != nil {
				t.Fatal(err)
			}
			permissions := decodeBody[schema.PermissionsResponseV1](t, d.do(t, http.MethodGet, "/v1/permissions", d.rootTok, ""))
			cut := schema.PutPermissionsRequestV1{Revision: permissions.Revision, Changes: []schema.PermissionChangeV1{
				{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false},
			}}
			if rec := d.do(t, http.MethodPut, "/v1/permissions", d.rootTok, inviteJSON(t, cut)); rec.Code != http.StatusOK {
				t.Fatalf("cut operator permission = %d %s", rec.Code, rec.Body)
			}
			result, err := d.srv.store.RecordRecoveryRequest(ctx, d.alice.Name, "192.0.2.8", d.srv.now())
			if err != nil || result != store.RecoveryRequestQueued {
				t.Fatalf("seed recovery request = %v, %v", result, err)
			}
			assertErrorBody(t, d.do(t, http.MethodGet, recoveryQueuePath, d.agentTok, ""), http.StatusForbidden, "forbidden")
			code, doc := front.describe(t, d)
			var catalog schema.AdminCatalogResponseV1
			if code != "ok" || json.Unmarshal(doc, &catalog) != nil {
				t.Fatalf("describe = %s %s", code, doc)
			}
			var recoveryActions int
			for _, entry := range catalog.Actions {
				if entry.Action == schema.AdminActionListRecoveryRequests || entry.Action == schema.AdminActionIssueRecoveryResetLink {
					recoveryActions++
					if !entry.Held || !entry.Gated || entry.Permission != schema.PermManageMembers {
						t.Errorf("recovery catalog entry = %+v", entry)
					}
				}
			}
			if recoveryActions != 2 {
				t.Fatalf("catalog has %d recovery actions, want 2", recoveryActions)
			}

			code, doc = front.submit(t, d, schema.AdminActionListRecoveryRequests, nil, "", "")
			if code != "ok" {
				t.Fatalf("submit list = %s %s", code, doc)
			}
			listApproval := approvalIDOf(t, doc)
			d.waitNtfy(t, 1, "approval to list recovery requests")
			if code, _ := front.run(t, d, listApproval); code != schema.ErrorCodeApprovalNotApproved {
				t.Errorf("list run before approval = %s", code)
			}
			decisionPath := fmt.Sprintf("/v1/approvals/%d/decisions", listApproval)
			assertErrorBody(t, d.do(t, http.MethodPost, decisionPath, delegateToken, `{"option_id":"run","reason":"check access"}`), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
			d.decide(t, listApproval, "run")
			d.waitNtfy(t, 2, "resolved approval to list")
			code, doc = front.run(t, d, listApproval)
			var ran schema.AdminActionResultV1
			if code != "ok" || json.Unmarshal(doc, &ran) != nil || ran.HTTPStatus != http.StatusOK {
				t.Fatalf("approved list run = %s %s", code, doc)
			}
			var list schema.ListRecoveryRequestsResponseV1
			if err := json.Unmarshal(ran.Result, &list); err != nil || len(list.Requests) != 1 || list.Requests[0].Name != d.alice.Name {
				t.Fatalf("approved list = %s, %v", ran.Result, err)
			}
			if code, _ := front.run(t, d, listApproval); code != schema.ErrorCodeApprovalAlreadyRun {
				t.Errorf("list replay = %s", code)
			}

			requestID := list.Requests[0].ID
			code, doc = front.submit(t, d, schema.AdminActionIssueRecoveryResetLink,
				&schema.AdminTargetV1{Kind: schema.AdminTargetRecoveryRequest, ID: requestID}, "", "")
			if code != "ok" || strings.Contains(string(doc), d.alice.Name) || strings.Contains(string(doc), list.Requests[0].Address) {
				t.Fatalf("submit issue = %s %s", code, doc)
			}
			issueApproval := approvalIDOf(t, doc)
			d.waitNtfy(t, 3, "approval to issue a recovery link")
			d.decide(t, issueApproval, "run")
			d.waitNtfy(t, 4, "resolved approval to issue")
			finishPath := fmt.Sprintf("%s/%d/issue?approval_id=%d", recoveryQueuePath, requestID, issueApproval)
			assertErrorBody(t, d.do(t, http.MethodPost, finishPath, d.rootTok, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
			code, doc = front.run(t, d, issueApproval)
			ran = schema.AdminActionResultV1{}
			if code != "ok" || json.Unmarshal(doc, &ran) != nil || ran.HTTPStatus != http.StatusAccepted ||
				strings.Contains(string(ran.Result), schema.SignInLinkCodePrefix) {
				t.Fatalf("approved issue run = %s %s", code, doc)
			}
			var handoff schema.RecoveryResetHandoffV1
			if err := json.Unmarshal(ran.Result, &handoff); err != nil || handoff.RequestID != requestID || handoff.ApprovalID != issueApproval {
				t.Fatalf("handoff = %+v, %v", handoff, err)
			}
			assertErrorBody(t, d.do(t, http.MethodPost, finishPath, d.agentTok, ""), http.StatusForbidden, "forbidden")
			mismatched := fmt.Sprintf("%s/%d/issue?approval_id=%d", recoveryQueuePath, requestID, listApproval)
			assertErrorBody(t, d.do(t, http.MethodPost, mismatched, d.rootTok, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
			opCred, opTok, err := d.srv.store.CreateRenewableCredential(ctx, "system", d.root.ID, "browser", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			assertErrorBody(t, d.do(t, http.MethodPost, finishPath, opTok, ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
			if _, err := d.db.ExecContext(ctx, "UPDATE credentials SET recent_auth_until = ? WHERE id = ?", d.srv.now().Add(time.Minute).UnixMilli(), opCred.ID); err != nil {
				t.Fatal(err)
			}
			rec := d.do(t, http.MethodPost, finishPath, opTok, "")
			if rec.Code != http.StatusCreated {
				t.Fatalf("operator completes handoff = %d %s", rec.Code, rec.Body)
			}
			link := decodeBody[schema.CreateSignInLinkResponseV1](t, rec).SignInLink
			if link.CreatedBy != d.root.ID || link.Purpose != schema.SignInLinkPurposeReset {
				t.Errorf("issued link = %+v", link)
			}
			assertErrorBody(t, d.do(t, http.MethodPost, finishPath, opTok, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)

			var chain []string
			subject := fmt.Sprintf("approval:%d", issueApproval)
			request := fmt.Sprintf("recovery_request:%d", requestID)
			for _, event := range d.audit(t) {
				if event.Subject == subject && event.Action != store.AuditAdminActionRefused {
					chain = append(chain, event.Action)
				}
				if event.Subject == request && (event.Action == store.AuditRecoveryRequestHandoff || event.Action == store.AuditRecoveryRequestIssued) {
					chain = append(chain, event.Action)
				}
			}
			want := []string{store.AuditApprovalCreated, store.AuditAdminActionRequested, "notify_sent",
				store.AuditDecisionCast, store.AuditApprovalResolved, "notify_sent", store.AuditRecoveryRequestHandoff,
				store.AuditAdminActionRan, store.AuditRecoveryRequestIssued}
			if strings.Join(chain, " ") != strings.Join(want, " ") {
				t.Errorf("approval audit = %v, want %v", chain, want)
			}
		})
	}
}
