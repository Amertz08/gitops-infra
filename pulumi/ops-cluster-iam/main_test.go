package main

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	roleType       = "aws:iam/role:Role"
	attachmentType = "aws:iam/rolePolicyAttachment:RolePolicyAttachment"
	rolePolicyType = "aws:iam/rolePolicy:RolePolicy"
)

type recordingMocks struct {
	mu        sync.Mutex
	resources []pulumi.MockResourceArgs
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	return args.Name + "_id", args.Inputs.Copy(), nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func runOps(t *testing.T) []pulumi.MockResourceArgs {
	t.Helper()
	t.Setenv("PULUMI_CONFIG", `{"aws:region":"us-east-1"}`)
	m := &recordingMocks{}
	if err := pulumi.RunErr(program, pulumi.WithMocks("ops-cluster-iam", "ops", m)); err != nil {
		t.Fatalf("ops stack: %v", err)
	}
	return m.resources
}

func ofType(rs []pulumi.MockResourceArgs, token string) []pulumi.MockResourceArgs {
	var out []pulumi.MockResourceArgs
	for _, r := range rs {
		if r.TypeToken == token {
			out = append(out, r)
		}
	}
	return out
}

// assumePrincipal returns the service principal of a role's trust policy.
func assumePrincipal(t *testing.T, r pulumi.MockResourceArgs) string {
	t.Helper()
	doc := r.Inputs[resource.PropertyKey("assumeRolePolicy")].StringValue()
	var parsed struct {
		Statement []struct {
			Principal map[string]string `json:"Principal"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("%s: bad trust policy: %v", r.Name, err)
	}
	if len(parsed.Statement) != 1 {
		t.Fatalf("%s: want 1 statement, got %d", r.Name, len(parsed.Statement))
	}
	return parsed.Statement[0].Principal["Service"]
}

func TestOpsClusterRoles(t *testing.T) {
	rs := runOps(t)

	wantPrincipals := map[string]string{
		"ops-cluster-role":           "eks.amazonaws.com",
		"ops-node-role":              "ec2.amazonaws.com",
		"ops-lbc-role":               "pods.eks.amazonaws.com",
		"ops-argocd-capability-role": "capabilities.eks.amazonaws.com",
		"ops-external-secrets-role":  "pods.eks.amazonaws.com",
	}
	roles := ofType(rs, roleType)
	if len(roles) != len(wantPrincipals) {
		t.Fatalf("want %d roles, got %d", len(wantPrincipals), len(roles))
	}
	for _, r := range roles {
		want, ok := wantPrincipals[r.Name]
		if !ok {
			t.Errorf("unexpected role %q", r.Name)
			continue
		}
		if got := assumePrincipal(t, r); got != want {
			t.Errorf("%s principal = %q, want %q", r.Name, got, want)
		}
	}

	var policies []string
	for _, a := range ofType(rs, attachmentType) {
		policies = append(policies, a.Name+"="+a.Inputs[resource.PropertyKey("policyArn")].StringValue())
	}
	sort.Strings(policies)
	want := []string{
		"ops-cluster-policy=arn:aws:iam::aws:policy/AmazonEKSClusterPolicy",
		"ops-node-policy-0=arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
		"ops-node-policy-1=arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
		"ops-node-policy-2=arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly",
	}
	if strings.Join(policies, "\n") != strings.Join(want, "\n") {
		t.Errorf("policy attachments = %v, want %v", policies, want)
	}
}

// policyStatement returns the sorted actions and the resource of a single-statement inline policy.
func policyStatement(t *testing.T, r pulumi.MockResourceArgs) ([]string, string) {
	t.Helper()
	doc := r.Inputs[resource.PropertyKey("policy")].StringValue()
	var parsed struct {
		Statement []struct {
			Action   []string `json:"Action"`
			Resource string   `json:"Resource"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("%s: bad policy: %v", r.Name, err)
	}
	if len(parsed.Statement) != 1 {
		t.Fatalf("%s: want 1 statement, got %d", r.Name, len(parsed.Statement))
	}
	actions := append([]string(nil), parsed.Statement[0].Action...)
	sort.Strings(actions)
	return actions, parsed.Statement[0].Resource
}

func TestOpsExternalSecretsPolicies(t *testing.T) {
	rs := runOps(t)

	policies := map[string]pulumi.MockResourceArgs{}
	for _, r := range ofType(rs, rolePolicyType) {
		policies[r.Name] = r
	}
	if len(policies) != 2 {
		t.Fatalf("want 2 inline role policies, got %d", len(policies))
	}

	cases := []struct {
		name     string
		resource string
		actions  []string
	}{
		{
			name:     "ops-external-secrets-ssm-read",
			resource: "arn:aws:ssm:*:*:parameter/ops-cluster/*",
			actions:  []string{"ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"},
		},
		{
			name:     "ops-external-secrets-assume-apps",
			resource: "arn:aws:iam::*:role/*-apps-external-secrets-role-*",
			actions:  []string{"sts:AssumeRole", "sts:TagSession"},
		},
	}
	for _, c := range cases {
		r, ok := policies[c.name]
		if !ok {
			t.Errorf("missing role policy %q", c.name)
			continue
		}
		actions, gotRes := policyStatement(t, r)
		if gotRes != c.resource {
			t.Errorf("%s resource = %q, want %q", c.name, gotRes, c.resource)
		}
		if strings.Join(actions, ",") != strings.Join(c.actions, ",") {
			t.Errorf("%s actions = %v, want %v", c.name, actions, c.actions)
		}
		if got := r.Inputs[resource.PropertyKey("role")].StringValue(); got != "ops-external-secrets-role_id" {
			t.Errorf("%s role = %q, want ops-external-secrets-role_id", c.name, got)
		}
	}
}
