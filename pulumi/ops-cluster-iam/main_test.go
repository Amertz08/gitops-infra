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
	if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
		return resource.PropertyMap{"accountId": resource.NewStringProperty("111122223333")}, nil
	}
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
		"ops-argocd-capability-role": "capabilities.eks.amazonaws.com",
		"ops-external-secrets-role":  "pods.eks.amazonaws.com",

		"ops-karpenter-controller-role": "pods.eks.amazonaws.com",
		"ops-karpenter-node-role":       "ec2.amazonaws.com",

		"ops-ebs-csi-driver-role": "pods.eks.amazonaws.com",
		"ops-loki-role":           "pods.eks.amazonaws.com",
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
		"ops-ebs-csi-driver-policy=arn:aws:iam::aws:policy/service-role/AmazonEBSCSIDriverPolicy",
		"ops-karpenter-node-policy-0=arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
		"ops-karpenter-node-policy-1=arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
		"ops-karpenter-node-policy-2=arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly",
		"ops-karpenter-node-policy-3=arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore",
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
		if strings.HasPrefix(r.Name, "ops-external-secrets-") {
			policies[r.Name] = r
		}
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

func TestOpsLokiStorage(t *testing.T) {
	rs := runOps(t)

	buckets := ofType(rs, "aws:s3/bucket:Bucket")
	if len(buckets) != 2 {
		t.Fatalf("want 2 buckets, got %d", len(buckets))
	}
	var names []string
	for _, b := range buckets {
		names = append(names, b.Inputs[resource.PropertyKey("bucket")].StringValue())
		if _, set := b.Inputs[resource.PropertyKey("forceDestroy")]; set {
			t.Errorf("%s sets forceDestroy; a non-empty log bucket must never be deleted", b.Name)
		}
	}
	sort.Strings(names)
	wantNames := []string{"ops-cluster-loki-chunks-111122223333", "ops-cluster-loki-ruler-111122223333"}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Errorf("bucket names = %v, want %v", names, wantNames)
	}

	blocks := ofType(rs, "aws:s3/bucketPublicAccessBlock:BucketPublicAccessBlock")
	if len(blocks) != 2 {
		t.Fatalf("want 2 public access blocks, got %d", len(blocks))
	}
	for _, b := range blocks {
		for _, k := range []string{"blockPublicAcls", "blockPublicPolicy", "ignorePublicAcls", "restrictPublicBuckets"} {
			if v := b.Inputs[resource.PropertyKey(k)]; !v.IsBool() || !v.BoolValue() {
				t.Errorf("%s %s = %v, want true", b.Name, k, v)
			}
		}
	}

	var policy *pulumi.MockResourceArgs
	for _, r := range ofType(rs, rolePolicyType) {
		if r.Name == "ops-loki-s3" {
			r := r
			policy = &r
		}
	}
	if policy == nil {
		t.Fatal("missing role policy ops-loki-s3")
	}
	if got := policy.Inputs[resource.PropertyKey("role")].StringValue(); got != "ops-loki-role_id" {
		t.Errorf("ops-loki-s3 role = %q, want ops-loki-role_id", got)
	}
	var doc struct {
		Statement []struct {
			Effect   string   `json:"Effect"`
			Action   []string `json:"Action"`
			Resource []string `json:"Resource"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(policy.Inputs[resource.PropertyKey("policy")].StringValue()), &doc); err != nil {
		t.Fatalf("bad policy: %v", err)
	}
	chunks, ruler := "arn:aws:s3:::"+wantNames[0], "arn:aws:s3:::"+wantNames[1]
	want := []struct {
		actions, resources string
	}{
		{"s3:ListBucket", chunks + "," + ruler},
		{"s3:GetObject,s3:PutObject,s3:DeleteObject", chunks + "/*," + ruler + "/*"},
	}
	if len(doc.Statement) != len(want) {
		t.Fatalf("want %d statements, got %d", len(want), len(doc.Statement))
	}
	for i, w := range want {
		s := doc.Statement[i]
		if s.Effect != "Allow" || strings.Join(s.Action, ",") != w.actions || strings.Join(s.Resource, ",") != w.resources {
			t.Errorf("statement %d = %+v, want actions %s resources %s", i, s, w.actions, w.resources)
		}
	}
}

// karpenterResources returns every resource string of a policy's statements.
func karpenterResources(t *testing.T, r pulumi.MockResourceArgs) []string {
	t.Helper()
	var doc struct {
		Statement []map[string]any `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(r.Inputs[resource.PropertyKey("policy")].StringValue()), &doc); err != nil {
		t.Fatalf("%s: bad policy: %v", r.Name, err)
	}
	var out []string
	for _, s := range doc.Statement {
		switch v := s["Resource"].(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, e := range v {
				out = append(out, e.(string))
			}
		}
	}
	return out
}

func TestOpsKarpenterControllerPolicies(t *testing.T) {
	rs := runOps(t)

	policies := map[string]pulumi.MockResourceArgs{}
	for _, r := range ofType(rs, rolePolicyType) {
		if strings.HasPrefix(r.Name, "ops-karpenter-") {
			policies[r.Name] = r
		}
	}
	names := []string{
		"ops-karpenter-eks-integration",
		"ops-karpenter-iam-integration",
		"ops-karpenter-interruption",
		"ops-karpenter-node-lifecycle",
		"ops-karpenter-resource-discovery",
	}
	if len(policies) != len(names) {
		t.Fatalf("want %d karpenter policies, got %d", len(names), len(policies))
	}
	for _, n := range names {
		r, ok := policies[n]
		if !ok {
			t.Errorf("missing role policy %q", n)
			continue
		}
		if got := r.Inputs[resource.PropertyKey("role")].StringValue(); got != "ops-karpenter-controller-role_id" {
			t.Errorf("%s role = %q", n, got)
		}
		doc := r.Inputs[resource.PropertyKey("policy")].StringValue()
		if !json.Valid([]byte(doc)) {
			t.Errorf("%s: invalid JSON", n)
		}
		if strings.Contains(doc, "{{") {
			t.Errorf("%s: unreplaced placeholder", n)
		}
	}

	contains := func(policy, res string) {
		t.Helper()
		for _, got := range karpenterResources(t, policies[policy]) {
			if got == res {
				return
			}
		}
		t.Errorf("%s missing resource %q", policy, res)
	}
	contains("ops-karpenter-iam-integration", "arn:aws:iam::*:role/ops-cluster-karpenter-node")
	contains("ops-karpenter-interruption", "arn:aws:sqs:us-east-1:*:ops-cluster-karpenter")
	contains("ops-karpenter-eks-integration", "arn:aws:eks:us-east-1:*:cluster/ops-cluster")

	var found bool
	for _, r := range ofType(rs, roleType) {
		if r.Name == "ops-karpenter-node-role" {
			found = true
			if got := r.Inputs[resource.PropertyKey("name")].StringValue(); got != "ops-cluster-karpenter-node" {
				t.Errorf("node role name = %q", got)
			}
		}
	}
	if !found {
		t.Error("missing ops-karpenter-node-role")
	}
}
