package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	clusterType           = "aws:eks/cluster:Cluster"
	addonType             = "aws:eks/addon:Addon"
	capabilityType        = "aws:eks/capability:Capability"
	accessEntryType       = "aws:eks/accessEntry:AccessEntry"
	accessPolicyAssocType = "aws:eks/accessPolicyAssociation:AccessPolicyAssociation"
	sgIngressType         = "aws:vpc/securityGroupIngressRule:SecurityGroupIngressRule"
	nlbType               = "aws:lb/loadBalancer:LoadBalancer"
	tgType                = "aws:lb/targetGroup:TargetGroup"
	listenerType          = "aws:lb/listener:Listener"
	podIdentityType       = "aws:eks/podIdentityAssociation:PodIdentityAssociation"
	iamRoleType           = "aws:iam/role:Role"
	stackRefType          = "pulumi:pulumi:StackReference"
	ssmParamType          = "aws:ssm/parameter:Parameter"
	recordType            = "aws:route53/record:Record"
	zoneType              = "aws:route53/zone:Zone"

	opsCapabilityRoleArn = "arn:aws:iam::111122223333:role/ops-argocd-capability-role"
	clusterAdminPolicy   = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"
)

type recordingMocks struct {
	mu           sync.Mutex
	resources    []pulumi.MockResourceArgs
	stackOutputs map[string]resource.PropertyMap
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	outs := args.Inputs.Copy()
	switch args.TypeToken {
	case stackRefType:
		outs = resource.PropertyMap{"outputs": resource.NewObjectProperty(m.stackOutputs[args.Name])}
	case nlbType:
		outs["dnsName"] = resource.NewStringProperty(args.Name + ".elb.example")
		outs["zoneId"] = resource.NewStringProperty("ZNLB")
	case clusterType:
		outs["arn"] = resource.NewStringProperty("arn:aws:eks:us-east-1:111122223333:cluster/" + outs["name"].StringValue())
		outs["endpoint"] = resource.NewStringProperty("https://example.eks")
		outs["certificateAuthority"] = resource.NewObjectProperty(resource.PropertyMap{
			"data": resource.NewStringProperty("Y2E="),
		})
		outs["identities"] = resource.NewArrayProperty([]resource.PropertyValue{
			resource.NewObjectProperty(resource.PropertyMap{
				"oidcs": resource.NewArrayProperty([]resource.PropertyValue{
					resource.NewObjectProperty(resource.PropertyMap{
						"issuer": resource.NewStringProperty("https://oidc.example"),
					}),
				}),
			}),
		})
	}
	return args.Name + "_id", outs, nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func stackConfig(stack string) map[string]string {
	return map[string]string{
		"aws:region":                     "us-east-1",
		"app-cluster:eksInstanceType":    "m5.large",
		"app-cluster:eksNodeCount":       "2",
		"app-cluster:networkingStackRef": "org/networking/" + stack,
		"app-cluster:iamStackRef":        "org/app-cluster-iam/" + stack,
		"app-cluster:dnsStackRef":        "org/dns/" + stack,
		"app-cluster:opsIamStackRef":     "org/ops-cluster-iam/ops",
	}
}

// networkingOutputs mirrors what the networking stack of the same environment exports.
func networkingOutputs(stack, octet string) resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"vpcId":            stack + "-vpc_id",
		"vpcCidr":          "10." + octet + ".0.0/16",
		"publicSubnetIds":  []string{stack + "-public-subnet-0_id", stack + "-public-subnet-1_id"},
		"privateSubnetIds": []string{stack + "-private-subnet-0_id", stack + "-private-subnet-1_id"},
		"opsVpcCidr":       "10.0.0.0/16",
	})
}

// iamOutputs mirrors what the app-cluster-iam stack of the same environment exports.
func iamOutputs(stack string) resource.PropertyMap {
	name := stack + "-apps"
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"clusterRoleArn":         "arn:aws:iam::111122223333:role/" + name + "-cluster-role",
		"nodeRoleArn":            "arn:aws:iam::111122223333:role/" + name + "-node-role",
		"lbcRoleArn":             "arn:aws:iam::111122223333:role/" + name + "-lbc-role",
		"lbcRoleName":            name + "-lbc-role",
		"externalSecretsRoleArn": "arn:aws:iam::111122223333:role/" + name + "-external-secrets-role",
	})
}

// dnsOutputs mirrors what the dns stack of the same environment exports.
func dnsOutputs(stack string) resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"internalZoneId":   "ZINT-" + stack,
		"internalZoneName": stack + ".internal",
		"publicZoneId":     "ZPUB-" + stack,
		"publicZoneName":   stack + ".adammertz.com",
	})
}

func objectOf(t *testing.T, v resource.PropertyValue) resource.PropertyMap {
	t.Helper()
	if !v.IsObject() {
		t.Fatalf("want object, got %v", v)
	}
	return v.ObjectValue()
}

func runStack(t *testing.T, stack string) []pulumi.MockResourceArgs {
	t.Helper()
	octet := map[string]string{"qa": "1", "prod": "2"}[stack]
	raw, err := json.Marshal(stackConfig(stack))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	m := &recordingMocks{stackOutputs: map[string]resource.PropertyMap{
		"networking-stack": networkingOutputs(stack, octet),
		"iam-stack":        iamOutputs(stack),
		"dns-stack":        dnsOutputs(stack),
		"ops-iam-stack": resource.NewPropertyMapFromMap(map[string]interface{}{
			"argocdCapabilityRoleArn": opsCapabilityRoleArn,
		}),
	}}
	if err := pulumi.RunErr(program, pulumi.WithMocks("app-cluster", stack, m)); err != nil {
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

func input(r pulumi.MockResourceArgs, key string) resource.PropertyValue {
	return r.Inputs[resource.PropertyKey(key)]
}

func withPrefix(rs []pulumi.MockResourceArgs, prefix string) []pulumi.MockResourceArgs {
	var out []pulumi.MockResourceArgs
	for _, r := range rs {
		if strings.HasPrefix(r.Name, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func cidrSet(rs []pulumi.MockResourceArgs) map[string]bool {
	out := map[string]bool{}
	for _, r := range rs {
		out[input(r, "cidrIpv4").StringValue()] = true
	}
	return out
}

func sameSet(got map[string]bool, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		if !got[w] {
			return false
		}
	}
	return true
}

func TestClusterArnSsmParameter(t *testing.T) {
	for _, tc := range []struct{ stack, name string }{
		{"qa", "qa-apps-cluster"},
		{"prod", "prod-apps-cluster"},
	} {
		t.Run(tc.stack, func(t *testing.T) {
			params := ofType(runStack(t, tc.stack), ssmParamType)
			if len(params) != 1 {
				t.Fatalf("want 1 SSM parameter, got %d", len(params))
			}
			p := params[0]
			if got, want := input(p, "name").StringValue(), "/"+tc.name+"/arn"; got != want {
				t.Errorf("name = %q, want %q", got, want)
			}
			if got := input(p, "type").StringValue(); got != "String" {
				t.Errorf("type = %q, want String", got)
			}
			if got, want := input(p, "insecureValue").StringValue(), "arn:aws:eks:us-east-1:111122223333:cluster/"+tc.name; got != want {
				t.Errorf("insecureValue = %q, want %q", got, want)
			}
			if !input(p, "value").IsNull() {
				t.Errorf("value must be unset so the ARN is not stored as a secret")
			}
		})
	}
}

func TestClusterIsPrivateWithPodIdentity(t *testing.T) {
	cases := []struct {
		stack, name string
	}{
		{"qa", "qa-apps"},
		{"prod", "prod-apps"},
	}
	for _, tc := range cases {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack)

			clusters := ofType(rs, clusterType)
			if len(clusters) != 1 {
				t.Fatalf("want 1 cluster, got %d", len(clusters))
			}
			if got := input(clusters[0], "name").StringValue(); got != tc.name+"-cluster" {
				t.Errorf("cluster name = %q, want %q", got, tc.name+"-cluster")
			}
			if got := objectOf(t, input(clusters[0], "tags"))["ClusterRole"].StringValue(); got != "apps" {
				t.Errorf("ClusterRole tag = %q, want apps", got)
			}
			vpcCfg := objectOf(t, input(clusters[0], "vpcConfig"))
			if vpcCfg["endpointPublicAccess"].BoolValue() {
				t.Errorf("endpointPublicAccess = true, want false")
			}
			if !vpcCfg["endpointPrivateAccess"].BoolValue() {
				t.Errorf("endpointPrivateAccess = false, want true")
			}
			access := objectOf(t, input(clusters[0], "accessConfig"))
			if got := access["authenticationMode"].StringValue(); got != "API_AND_CONFIG_MAP" {
				t.Errorf("authenticationMode = %q, want API_AND_CONFIG_MAP", got)
			}

			addons := ofType(rs, addonType)
			if len(addons) != 1 {
				t.Fatalf("want 1 addon, got %d", len(addons))
			}
			if got := input(addons[0], "addonName").StringValue(); got != "eks-pod-identity-agent" {
				t.Errorf("addonName = %q, want eks-pod-identity-agent", got)
			}

			rules := withPrefix(ofType(rs, sgIngressType), tc.name+"-api-ingress-")
			if len(rules) != 1 {
				t.Fatalf("want 1 API SG ingress rule, got %d", len(rules))
			}
			if got := input(rules[0], "cidrIpv4").StringValue(); got != "10.0.0.0/16" {
				t.Errorf("cidrIpv4 = %q, want 10.0.0.0/16", got)
			}
			if from, to := input(rules[0], "fromPort").NumberValue(), input(rules[0], "toPort").NumberValue(); from != 443 || to != 443 {
				t.Errorf("ports = %v-%v, want 443-443", from, to)
			}
		})
	}
}

func TestEachClusterHasPublicAndInternalNlb(t *testing.T) {
	cases := []struct {
		stack, name   string
		internalCidrs []string
	}{
		{"qa", "qa-apps", []string{"10.1.0.0/16", "10.0.0.0/16"}},
		{"prod", "prod-apps", []string{"10.2.0.0/16", "10.0.0.0/16"}},
	}
	for _, tc := range cases {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack)

			nlbs := ofType(rs, nlbType)
			if len(nlbs) != 2 {
				t.Fatalf("want 2 NLBs, got %d", len(nlbs))
			}
			byName := map[string]pulumi.MockResourceArgs{}
			for _, r := range nlbs {
				byName[r.Name] = r
			}
			for _, want := range []struct {
				scheme, subnetKind string
				internal           bool
			}{
				{"pub", "public", false},
				{"int", "private", true},
			} {
				r, ok := byName[tc.name+"-"+want.scheme+"-nlb"]
				if !ok {
					t.Fatalf("missing NLB %s-%s-nlb in %v", tc.name, want.scheme, byName)
				}
				if got := input(r, "loadBalancerType").StringValue(); got != "network" {
					t.Errorf("%s loadBalancerType = %q, want network", r.Name, got)
				}
				if got := input(r, "internal").BoolValue(); got != want.internal {
					t.Errorf("%s internal = %v, want %v", r.Name, got, want.internal)
				}
				var subnets []string
				for _, v := range input(r, "subnets").ArrayValue() {
					subnets = append(subnets, v.StringValue())
				}
				wantSubnets := []string{
					tc.stack + "-" + want.subnetKind + "-subnet-0_id",
					tc.stack + "-" + want.subnetKind + "-subnet-1_id",
				}
				if strings.Join(subnets, ",") != strings.Join(wantSubnets, ",") {
					t.Errorf("%s subnets = %v, want %v", r.Name, subnets, wantSubnets)
				}
			}

			tgs := ofType(rs, tgType)
			if len(tgs) != 4 {
				t.Fatalf("want 4 target groups, got %d", len(tgs))
			}
			tgPorts := map[string]float64{}
			for _, r := range tgs {
				tgPorts[r.Name] = input(r, "port").NumberValue()
				if got := input(r, "targetType").StringValue(); got != "ip" {
					t.Errorf("%s targetType = %q, want ip", r.Name, got)
				}
				if got := input(r, "protocol").StringValue(); got != "TCP" {
					t.Errorf("%s protocol = %q, want TCP", r.Name, got)
				}
				if got := input(r, "preserveClientIp").StringValue(); got != "false" {
					t.Errorf("%s preserveClientIp = %q, want false", r.Name, got)
				}
			}
			for _, s := range []string{"pub", "int"} {
				if tgPorts[tc.name+"-"+s+"-http"] != 10080 || tgPorts[tc.name+"-"+s+"-https"] != 10443 {
					t.Errorf("%s target group ports = %v, want http 10080 and https 10443", s, tgPorts)
				}
			}

			listeners := ofType(rs, listenerType)
			if len(listeners) != 4 {
				t.Fatalf("want 4 listeners, got %d", len(listeners))
			}
			listenerPorts := map[string]float64{}
			for _, r := range listeners {
				listenerPorts[r.Name] = input(r, "port").NumberValue()
			}
			for _, s := range []string{"pub", "int"} {
				for _, l := range []struct {
					suffix string
					port   float64
				}{{"80", 80}, {"443", 443}} {
					name := tc.name + "-" + s + "-" + l.suffix
					if listenerPorts[name] != l.port {
						t.Errorf("listener %s port = %v, want %v (all: %v)", name, listenerPorts[name], l.port, listenerPorts)
					}
				}
			}

			ingress := ofType(rs, sgIngressType)
			if got := cidrSet(withPrefix(ingress, tc.name+"-int-nlb-in-")); !sameSet(got, tc.internalCidrs...) {
				t.Errorf("internal NLB CIDRs = %v, want %v", got, tc.internalCidrs)
			}
			if got := cidrSet(withPrefix(ingress, tc.name+"-pub-nlb-in-")); !sameSet(got, "0.0.0.0/0") {
				t.Errorf("public NLB CIDRs = %v, want only 0.0.0.0/0", got)
			}

			pias := withPrefix(ofType(rs, podIdentityType), tc.name+"-lbc-pod-identity")
			if len(pias) != 1 {
				t.Fatalf("want 1 pod identity association, got %d", len(pias))
			}
			if got := input(pias[0], "namespace").StringValue(); got != "kube-system" {
				t.Errorf("namespace = %q, want kube-system", got)
			}
			if got := input(pias[0], "serviceAccount").StringValue(); got != "aws-load-balancer-controller" {
				t.Errorf("serviceAccount = %q, want aws-load-balancer-controller", got)
			}
		})
	}
}

func TestAppsClustersGrantArgoCdAccess(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)

			if n := len(ofType(rs, capabilityType)); n != 0 {
				t.Errorf("capabilities = %d, want 0", n)
			}
			entries := ofType(rs, accessEntryType)
			if len(entries) != 1 {
				t.Fatalf("want 1 access entry, got %d", len(entries))
			}
			if got := input(entries[0], "principalArn").StringValue(); got != opsCapabilityRoleArn {
				t.Errorf("access entry principalArn = %q, want %q", got, opsCapabilityRoleArn)
			}
			assocs := ofType(rs, accessPolicyAssocType)
			if len(assocs) != 1 {
				t.Fatalf("want 1 access policy association, got %d", len(assocs))
			}
			if got := input(assocs[0], "principalArn").StringValue(); got != opsCapabilityRoleArn {
				t.Errorf("association principalArn = %q, want %q", got, opsCapabilityRoleArn)
			}
			if got := input(assocs[0], "policyArn").StringValue(); got != clusterAdminPolicy {
				t.Errorf("policyArn = %q, want %q", got, clusterAdminPolicy)
			}
		})
	}
}

func TestAppExternalSecretsPodIdentity(t *testing.T) {
	for _, tc := range []struct{ stack, name string }{
		{"qa", "qa-apps"},
		{"prod", "prod-apps"},
	} {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack)
			if n := len(ofType(rs, podIdentityType)); n != 2 {
				t.Fatalf("want 2 pod identity associations, got %d", n)
			}
			pias := withPrefix(ofType(rs, podIdentityType), tc.name+"-external-secrets-pod-identity")
			if len(pias) != 1 {
				t.Fatalf("want 1 external-secrets pod identity association, got %d", len(pias))
			}
			checks := map[string]string{
				"namespace":      "external-secrets",
				"serviceAccount": "external-secrets",
				"roleArn":        "arn:aws:iam::111122223333:role/" + tc.name + "-external-secrets-role",
				"clusterName":    tc.name + "-cluster",
			}
			for key, want := range checks {
				if got := input(pias[0], key).StringValue(); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestClustersUseExternalIamRoles(t *testing.T) {
	cases := []struct {
		stack, name string
	}{
		{"qa", "qa-apps"},
		{"prod", "prod-apps"},
	}
	for _, tc := range cases {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack)

			if n := len(ofType(rs, iamRoleType)); n != 0 {
				t.Errorf("clusters stack creates %d IAM roles, want 0", n)
			}
			clusters := ofType(rs, clusterType)
			if got := input(clusters[0], "roleArn").StringValue(); got != "arn:aws:iam::111122223333:role/"+tc.name+"-cluster-role" {
				t.Errorf("cluster roleArn = %q", got)
			}
			nodeGroups := ofType(rs, "aws:eks/nodeGroup:NodeGroup")
			if len(nodeGroups) != 1 {
				t.Fatalf("want 1 node group, got %d", len(nodeGroups))
			}
			if got := input(nodeGroups[0], "nodeRoleArn").StringValue(); got != "arn:aws:iam::111122223333:role/"+tc.name+"-node-role" {
				t.Errorf("nodeRoleArn = %q", got)
			}
			lbcPolicies := ofType(rs, "aws:iam/rolePolicy:RolePolicy")
			if len(lbcPolicies) != 1 {
				t.Fatalf("want 1 LBC role policy, got %d", len(lbcPolicies))
			}
			if got := input(lbcPolicies[0], "role").StringValue(); got != tc.name+"-lbc-role" {
				t.Errorf("LBC policy role = %q, want %q", got, tc.name+"-lbc-role")
			}
			pias := withPrefix(ofType(rs, podIdentityType), tc.name+"-lbc-pod-identity")
			if got := input(pias[0], "roleArn").StringValue(); got != "arn:aws:iam::111122223333:role/"+tc.name+"-lbc-role" {
				t.Errorf("pod identity roleArn = %q", got)
			}
		})
	}
}

func TestAppStackReferencesNoOpsCluster(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)

			var refs []string
			for _, r := range ofType(rs, stackRefType) {
				refs = append(refs, r.Name)
			}
			if len(refs) != 4 || !sameSet(map[string]bool{"networking-stack": true, "iam-stack": true, "ops-iam-stack": true, "dns-stack": true}, refs...) {
				t.Errorf("stack references = %v, want exactly networking-stack, iam-stack, ops-iam-stack, dns-stack", refs)
			}
		})
	}
}

func TestAppNlbRecords(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack)
			if zs := ofType(rs, zoneType); len(zs) != 0 {
				t.Errorf("created %d zones, want 0 (owned by dns project)", len(zs))
			}
			records := ofType(rs, recordType)
			if len(records) != 2 {
				t.Fatalf("got %d records, want 2", len(records))
			}
			byName := map[string]pulumi.MockResourceArgs{}
			for _, r := range records {
				byName[input(r, "name").StringValue()] = r
			}
			want := []struct{ name, zoneId, alias string }{
				{"apps.nlb." + stack + ".adammertz.com", "ZPUB-" + stack, stack + "-apps-pub-nlb.elb.example"},
				{"apps.nlb." + stack + ".internal", "ZINT-" + stack, stack + "-apps-int-nlb.elb.example"},
			}
			for _, w := range want {
				r, ok := byName[w.name]
				if !ok {
					t.Errorf("no record named %s", w.name)
					continue
				}
				if got := input(r, "type").StringValue(); got != "A" {
					t.Errorf("%s type = %s, want A", w.name, got)
				}
				if got := input(r, "zoneId").StringValue(); got != w.zoneId {
					t.Errorf("%s zoneId = %s, want %s", w.name, got, w.zoneId)
				}
				aliases := input(r, "aliases").ArrayValue()
				if len(aliases) != 1 {
					t.Errorf("%s has %d aliases, want 1", w.name, len(aliases))
					continue
				}
				a := objectOf(t, aliases[0])
				if got := a["name"].StringValue(); got != w.alias {
					t.Errorf("%s alias name = %s, want %s", w.name, got, w.alias)
				}
				if got := a["zoneId"].StringValue(); got != "ZNLB" {
					t.Errorf("%s alias zoneId = %s, want ZNLB", w.name, got)
				}
			}
		})
	}
}

func TestRejectsOpsStack(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"aws:region": "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	err = pulumi.RunErr(program, pulumi.WithMocks("app-cluster", "ops", &recordingMocks{}))
	if err == nil || !strings.Contains(err.Error(), "unknown stack: ops") {
		t.Errorf("err = %v, want unknown stack: ops", err)
	}
}

func TestToStringRejectsMissingOutput(t *testing.T) {
	if _, err := toString("lbcRoleArn", nil); err == nil {
		t.Errorf("toString(nil) returned no error")
	}
	if got, err := toString("lbcRoleArn", "arn"); err != nil || got != "arn" {
		t.Errorf("toString(string) = %q, %v", got, err)
	}
}
