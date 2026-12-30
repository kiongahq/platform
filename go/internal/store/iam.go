package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/policy"
)

// IAM resources are documents: groups, versioned policies, immutable policy
// revisions, and attachments binding a policy to a user or a group. Every
// mutation is audited by the Documents backend in the same transaction.
const (
	GroupKind            = "group"
	PolicyKind           = "policy"
	PolicyRevisionKind   = "policy_revision"
	PolicyAttachmentKind = "policy_attachment"
)

// Principal types a policy can be attached to.
const (
	PrincipalUser  = "user"
	PrincipalGroup = "group"
)

// Group is a named set of subjects that policies can be attached to.
type Group struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Members     []string  `json:"members"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   string    `json:"updated_by,omitempty"`
}

// PolicyRevision is an immutable snapshot of one policy version.
type PolicyRevision struct {
	PolicyID  string        `json:"policy_id"`
	Version   int           `json:"version"`
	Policy    policy.Policy `json:"policy"`
	Author    string        `json:"author"`
	CreatedAt time.Time     `json:"created_at"`
}

// PolicyAttachment binds a policy to a user or a group.
type PolicyAttachment struct {
	ID            string    `json:"id"`
	PolicyID      string    `json:"policy_id"`
	PrincipalType string    `json:"principal_type"`
	PrincipalID   string    `json:"principal_id"`
	CreatedAt     time.Time `json:"created_at"`
	CreatedBy     string    `json:"created_by"`
}

// AttachmentID is deterministic, so attaching twice is a conflict rather
// than a duplicate.
func AttachmentID(policyID, principalType, principalID string) string {
	return policyID + ":" + principalType + ":" + principalID
}

// ---- groups -----------------------------------------------------------------

// Groups lists every group sorted by ID.
func Groups(docs Documents) []Group {
	groups := ListDocs[Group](docs, GroupKind)
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	return groups
}

// SaveGroup creates (create=true) or replaces a group's name, description
// and members. Creating an existing ID is ErrConflict; updating a missing
// one is ErrNotFound.
func SaveGroup(docs Documents, group Group, create bool, actor string) (Group, error) {
	action := "iam.group.updated"
	if create {
		action = "iam.group.created"
	}
	return UpdateDoc(docs, GroupKind, group.ID, func(current Group, exists bool) (Group, error) {
		if create && exists {
			return current, fmt.Errorf("%w: group %s already exists", ErrConflict, group.ID)
		}
		if !create && !exists {
			return current, ErrNotFound
		}
		now := time.Now().UTC()
		group.CreatedAt, group.UpdatedAt, group.UpdatedBy = now, now, actorOrAnonymous(actor)
		if exists {
			group.CreatedAt = current.CreatedAt
		}
		group.Members = unique(group.Members)
		return group, nil
	}, action, actor)
}

// DeleteGroup removes a group that has no policy attachments.
func DeleteGroup(docs Documents, id, actor string) error {
	attachments, err := AttachmentsFor(docs, PrincipalGroup, id)
	if err != nil {
		return err
	}
	if n := len(attachments); n > 0 {
		return fmt.Errorf("%w: group %s has %d policy attachments; detach them first", ErrConflict, id, n)
	}
	return docs.DeleteDocument(GroupKind, id, "iam.group.deleted", actor)
}

// ---- policies -----------------------------------------------------------------

// Policies lists customer-managed policies sorted by ID.
func Policies(docs Documents) []policy.Policy {
	items := ListDocs[policy.Policy](docs, PolicyKind)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

// CreatePolicy stores version 1 of a validated policy and its revision.
func CreatePolicy(docs Documents, p policy.Policy, actor string) (policy.Policy, error) {
	saved, err := UpdateDoc(docs, PolicyKind, p.ID, func(current policy.Policy, exists bool) (policy.Policy, error) {
		if exists {
			return current, fmt.Errorf("%w: policy %s already exists", ErrConflict, p.ID)
		}
		now := time.Now().UTC()
		p.Version, p.Managed = 1, false
		p.CreatedAt, p.UpdatedAt = now, now
		p.CreatedBy, p.UpdatedBy = actorOrAnonymous(actor), actorOrAnonymous(actor)
		return p, nil
	}, "iam.policy.created", actor)
	if err != nil {
		return saved, err
	}
	return saved, recordPolicyRevision(docs, saved, actor)
}

// UpdatePolicy replaces a policy's content and bumps its version. When
// expectedVersion is non-zero it must equal the current version, so two
// editors cannot silently overwrite each other (ErrConflict).
func UpdatePolicy(docs Documents, id string, p policy.Policy, expectedVersion int, actor string) (policy.Policy, error) {
	saved, err := UpdateDoc(docs, PolicyKind, id, func(current policy.Policy, exists bool) (policy.Policy, error) {
		if !exists {
			return current, ErrNotFound
		}
		if expectedVersion != 0 && expectedVersion != current.Version {
			return current, fmt.Errorf("%w: policy %s is at version %d, not %d; reload and reapply your change", ErrConflict, id, current.Version, expectedVersion)
		}
		current.Name, current.Description, current.Statements = p.Name, p.Description, p.Statements
		current.Version++
		current.UpdatedAt, current.UpdatedBy = time.Now().UTC(), actorOrAnonymous(actor)
		return current, nil
	}, "iam.policy.updated", actor)
	if err != nil {
		return saved, err
	}
	return saved, recordPolicyRevision(docs, saved, actor)
}

// DeletePolicy removes a policy that is not attached anywhere. Its
// revisions are kept as history.
func DeletePolicy(docs Documents, id, actor string) error {
	attachments, err := AttachmentsForPolicy(docs, id)
	if err != nil {
		return err
	}
	if n := len(attachments); n > 0 {
		return fmt.Errorf("%w: policy %s is attached to %d principals; detach it first", ErrConflict, id, n)
	}
	return docs.DeleteDocument(PolicyKind, id, "iam.policy.deleted", actor)
}

func policyRevisionID(id string, version int) string { return fmt.Sprintf("%s@%d", id, version) }

// recordPolicyRevision writes the immutable snapshot of p's current
// version. A revision is never overwritten.
func recordPolicyRevision(docs Documents, p policy.Policy, actor string) error {
	_, err := UpdateDoc(docs, PolicyRevisionKind, policyRevisionID(p.ID, p.Version), func(current PolicyRevision, exists bool) (PolicyRevision, error) {
		if exists {
			return current, fmt.Errorf("%w: revision %d of policy %s already exists", ErrConflict, p.Version, p.ID)
		}
		return PolicyRevision{PolicyID: p.ID, Version: p.Version, Policy: p, Author: actorOrAnonymous(actor), CreatedAt: p.UpdatedAt}, nil
	}, "iam.policy_revision.created", actor)
	return err
}

// PolicyRevisions lists a policy's revisions, newest first.
func PolicyRevisions(docs Documents, id string) []PolicyRevision {
	out := []PolicyRevision{}
	for _, revision := range ListDocs[PolicyRevision](docs, PolicyRevisionKind) {
		if revision.PolicyID == id {
			out = append(out, revision)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	return out
}

// GetPolicyRevision returns one revision or ErrNotFound.
func GetPolicyRevision(docs Documents, id string, version int) (PolicyRevision, error) {
	return GetDoc[PolicyRevision](docs, PolicyRevisionKind, policyRevisionID(id, version))
}

// ---- attachments ----------------------------------------------------------------

// Attachments lists every attachment sorted by ID.
func Attachments(docs Documents) []PolicyAttachment {
	items := ListDocs[PolicyAttachment](docs, PolicyAttachmentKind)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

// readAttachments is Attachments for a caller that decides on the result: a
// failed read is an error, not "nothing attached".
func readAttachments(docs Documents, keep func(PolicyAttachment) bool) ([]PolicyAttachment, error) {
	items, err := ReadDocs[PolicyAttachment](docs, PolicyAttachmentKind)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(item PolicyAttachment) bool { return !keep(item) })
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

// AttachmentsFor lists the attachments of one principal.
func AttachmentsFor(docs Documents, principalType, principalID string) ([]PolicyAttachment, error) {
	return readAttachments(docs, func(item PolicyAttachment) bool {
		return item.PrincipalType == principalType && item.PrincipalID == principalID
	})
}

// AttachmentsForPolicy lists where one policy is attached.
func AttachmentsForPolicy(docs Documents, policyID string) ([]PolicyAttachment, error) {
	return readAttachments(docs, func(item PolicyAttachment) bool { return item.PolicyID == policyID })
}

// Attach binds a policy to a principal. Attaching the same pair twice is
// ErrConflict.
func Attach(docs Documents, policyID, principalType, principalID, actor string) (PolicyAttachment, error) {
	if principalType != PrincipalUser && principalType != PrincipalGroup {
		return PolicyAttachment{}, errors.New("principal_type must be user or group")
	}
	if strings.TrimSpace(principalID) == "" || strings.TrimSpace(policyID) == "" {
		return PolicyAttachment{}, errors.New("policy_id and principal_id are required")
	}
	id := AttachmentID(policyID, principalType, principalID)
	return UpdateDoc(docs, PolicyAttachmentKind, id, func(current PolicyAttachment, exists bool) (PolicyAttachment, error) {
		if exists {
			return current, fmt.Errorf("%w: policy %s is already attached to %s %s", ErrConflict, policyID, principalType, principalID)
		}
		return PolicyAttachment{ID: id, PolicyID: policyID, PrincipalType: principalType, PrincipalID: principalID, CreatedAt: time.Now().UTC(), CreatedBy: actorOrAnonymous(actor)}, nil
	}, "iam.policy.attached", actor)
}

// Detach removes an attachment.
func Detach(docs Documents, id, actor string) error {
	return docs.DeleteDocument(PolicyAttachmentKind, id, "iam.policy.detached", actor)
}

// AttachedBindings returns the subject's groups and every policy attached
// to the subject directly or through those groups. Attachments to deleted
// policies are skipped. An error means a policy may be missing from the
// result, and it may be one that denies: the caller must not allow anything.
//
// Everything is read at one moment. A denial that moves from a person to a group
// is therefore always found, in one place or the other.
func AttachedBindings(docs Documents, subject string) ([]string, []policy.Binding, error) {
	stored, err := docs.ReadDocumentsTogether(GroupKind, PolicyAttachmentKind, PolicyKind)
	if err != nil {
		return []string{}, nil, err
	}
	groups, attachments, policies := []string{}, []PolicyAttachment{}, map[string]json.RawMessage{}
	for _, doc := range stored {
		switch doc.Kind {
		case GroupKind:
			// Only what the decision needs is decoded, so damage elsewhere in the
			// record costs nobody their access.
			var group struct {
				Members []string `json:"members"`
			}
			err := json.Unmarshal(doc.Payload, &group)
			// A group without members has an empty list, and nobody has no name.
			if err == nil && (group.Members == nil || slices.Contains(group.Members, "")) {
				err = errors.New("it does not say who its members are")
			}
			if err != nil {
				return []string{}, nil, damaged(doc, err)
			}
			if slices.Contains(group.Members, subject) {
				groups = append(groups, doc.ID)
			}
		case PolicyAttachmentKind:
			var item struct {
				PolicyID      string `json:"policy_id"`
				PrincipalType string `json:"principal_type"`
				PrincipalID   string `json:"principal_id"`
			}
			err := json.Unmarshal(doc.Payload, &item)
			if err == nil && (item.PolicyID == "" || item.PrincipalID == "" || (item.PrincipalType != PrincipalUser && item.PrincipalType != PrincipalGroup)) {
				err = errors.New("it does not say what is attached to whom")
			}
			if err != nil {
				return []string{}, nil, damaged(doc, err)
			}
			attachments = append(attachments, PolicyAttachment{ID: doc.ID, PolicyID: item.PolicyID, PrincipalType: item.PrincipalType, PrincipalID: item.PrincipalID})
		case PolicyKind:
			policies[doc.ID] = doc.Payload
		}
	}
	sort.Strings(groups)
	sort.Slice(attachments, func(i, j int) bool { return attachments[i].ID < attachments[j].ID })
	bindings := []policy.Binding{}
	for _, item := range attachments {
		if (item.PrincipalType == PrincipalUser && item.PrincipalID != subject) || (item.PrincipalType == PrincipalGroup && !slices.Contains(groups, item.PrincipalID)) {
			continue
		}
		raw, ok := policies[item.PolicyID]
		if !ok {
			continue
		}
		var p policy.Policy
		err := json.Unmarshal(raw, &p)
		if err == nil {
			if issues := policy.NormalizeStored(&p, ResourceProfileNames()); len(issues) > 0 {
				err = fmt.Errorf("%s %s", issues[0].Field, issues[0].Message)
			}
		}
		if err != nil {
			return groups, nil, damaged(Document{Kind: PolicyKind, ID: item.PolicyID}, err)
		}
		bindings = append(bindings, policy.Binding{Policy: p, Source: item.PrincipalType + ":" + item.PrincipalID})
	}
	return groups, bindings, nil
}

// damaged names the record, so an operator can find and repair it. Until then it
// may hold a denial for anyone.
func damaged(doc Document, err error) error {
	return unavailable(fmt.Errorf("the stored %s %q is %w: %w", doc.Kind, doc.ID, ErrDamaged, err))
}
