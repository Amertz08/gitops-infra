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
	stackRefType   = "pulumi:pulumi:StackReference"

	opsEsoRoleArn = "arn:aws:iam::111122223333:role/ops-external-secrets-role"
	appConfig     = `{"aws:region":"us-east-1","app-cluster-iam:opsIamStackRef":"org/ops-cluster-iam/ops"}`
)

type recordingMocks struct {
	mu        sync.Mutex
	resources []pulumi.MockResourceArgs
	// stackOutputs are the outputs every StackReference resolves to.
	stackOutputs resource.PropertyMap
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	if args.TypeToken == stackRefType {
		return args.Name + "_id", resource.PropertyMap{
			"outputs": resource.NewObjectProperty(m.stackOutputs),
		}, nil
	}
	return args.Name + "_id", args.Inputs.Copy(), nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func opsStackOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"externalSecretsRoleArn": opsEsoRoleArn,
	})
}

func runStack(t *testing.T, stack string) []pulumi.MockResourceArgs {
	t.Helper()
	t.Setenv("PULUMI_CONFIG", appConfig)
	m := &recordingMocks{stackOutputs: opsStackOutputs()}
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

// assumePrincipals returns every trust-policy principal as "<key>:<value>", sorted and comma-joined.
func assumePrincipals(t *testing.T, r pulumi.MockResourceArgs) string {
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
	if len(parsed.Statement) == 0 {
		t.Fatalf("%s: trust policy has no statements", r.Name)
	}
	var principals []string
	for _, s := range parsed.Statement {
		for k, v := range s.Principal {
			principals = append(principals, k+":"+v)
		}
	}
	sort.Strings(principals)
	return strings.Join(principals, ",")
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

func TestAppClusterRoles(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)
			prefix := stack + "-apps-"

			wantPrincipals := map[string]string{
				prefix + "cluster-role":          "Service:eks.amazonaws.com",
				prefix + "node-role":             "Service:ec2.amazonaws.com",
				prefix + "lbc-role":              "Service:pods.eks.amazonaws.com",
				prefix + "external-secrets-role": "AWS:" + opsEsoRoleArn + ",Service:pods.eks.amazonaws.com",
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
				if got := assumePrincipals(t, r); got != want {
					t.Errorf("%s principals = %q, want %q", r.Name, got, want)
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

func TestAppExternalSecretsPolicy(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)
			prefix := stack + "-apps-"

			// The ESO trust policy must allow both the ops ESO role and Pod Identity, each with sts:AssumeRole and sts:TagSession.
			for _, r := range ofType(rs, roleType) {
				if r.Name != prefix+"external-secrets-role" {
					continue
				}
				var doc struct {
					Statement []struct {
						Action []string `json:"Action"`
					} `json:"Statement"`
				}
				if err := json.Unmarshal([]byte(r.Inputs[resource.PropertyKey("assumeRolePolicy")].StringValue()), &doc); err != nil {
					t.Fatalf("bad ESO trust policy: %v", err)
				}
				if len(doc.Statement) != 2 {
					t.Fatalf("ESO trust policy: want 2 statements, got %d", len(doc.Statement))
				}
				for i, s := range doc.Statement {
					if strings.Join(s.Action, ",") != "sts:AssumeRole,sts:TagSession" {
						t.Errorf("ESO trust statement %d actions = %v", i, s.Action)
					}
				}
			}

			policies := ofType(rs, rolePolicyType)
			if len(policies) != 1 {
				t.Fatalf("want 1 inline role policy, got %d", len(policies))
			}
			r := policies[0]
			if r.Name != prefix+"external-secrets-ssm-read" {
				t.Fatalf("role policy name = %q", r.Name)
			}
			actions, res := policyStatement(t, r)
			if want := "arn:aws:ssm:*:*:parameter/" + stack + "-apps-cluster/*"; res != want {
				t.Errorf("resource = %q, want %q", res, want)
			}
			if got := strings.Join(actions, ","); got != "ssm:GetParameter,ssm:GetParameters,ssm:GetParametersByPath" {
				t.Errorf("actions = %q", got)
			}
			if got := r.Inputs[resource.PropertyKey("role")].StringValue(); got != prefix+"external-secrets-role_id" {
				t.Errorf("role = %q, want %s", got, prefix+"external-secrets-role_id")
			}
		})
	}
}

func TestAppStackRequiresOpsEsoOutput(t *testing.T) {
	t.Setenv("PULUMI_CONFIG", appConfig)
	m := &recordingMocks{stackOutputs: resource.PropertyMap{}}
	err := pulumi.RunErr(program, pulumi.WithMocks("app-cluster-iam", "qa", m))
	if err == nil || !strings.Contains(err.Error(), "externalSecretsRoleArn") {
		t.Fatalf("want error naming externalSecretsRoleArn, got %v", err)
	}
}
