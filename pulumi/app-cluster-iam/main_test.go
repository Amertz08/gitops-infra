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

func runStack(t *testing.T, stack string) []pulumi.MockResourceArgs {
	t.Helper()
	t.Setenv("PULUMI_CONFIG", `{"aws:region":"us-east-1"}`)
	m := &recordingMocks{}
	if err := pulumi.RunErr(program, pulumi.WithMocks("app-cluster-iam", stack, m)); err != nil {
		t.Fatalf("%s stack: %v", stack, err)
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

func TestAppClusterRoles(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)
			prefix := stack + "-apps-"

			wantPrincipals := map[string]string{
				prefix + "cluster-role": "eks.amazonaws.com",
				prefix + "node-role":    "ec2.amazonaws.com",
				prefix + "lbc-role":     "pods.eks.amazonaws.com",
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
				prefix + "cluster-policy=arn:aws:iam::aws:policy/AmazonEKSClusterPolicy",
				prefix + "node-policy-0=arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
				prefix + "node-policy-1=arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
				prefix + "node-policy-2=arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly",
			}
			if strings.Join(policies, "\n") != strings.Join(want, "\n") {
				t.Errorf("policy attachments = %v, want %v", policies, want)
			}
		})
	}
}
