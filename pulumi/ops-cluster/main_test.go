package main

import (
	"encoding/json"
	"fmt"
	"reflect"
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
	accessPolicyAssocType = "aws:eks/accessPolicyAssociation:AccessPolicyAssociation"
	sgIngressType         = "aws:vpc/securityGroupIngressRule:SecurityGroupIngressRule"
	sgEgressType          = "aws:vpc/securityGroupEgressRule:SecurityGroupEgressRule"
	nodeGroupType         = "aws:eks/nodeGroup:NodeGroup"
	asgAttachmentType     = "aws:autoscaling/attachment:Attachment"
	nlbType               = "aws:lb/loadBalancer:LoadBalancer"
	tgType                = "aws:lb/targetGroup:TargetGroup"
	listenerType          = "aws:lb/listener:Listener"
	podIdentityType       = "aws:eks/podIdentityAssociation:PodIdentityAssociation"
	iamRoleType           = "aws:iam/role:Role"
	stackRefType          = "pulumi:pulumi:StackReference"
	ssmParamType          = "aws:ssm/parameter:Parameter"
	accessEntryType       = "aws:eks/accessEntry:AccessEntry"
	queueType             = "aws:sqs/queue:Queue"
	queuePolicyType       = "aws:sqs/queuePolicy:QueuePolicy"
	eventRuleType         = "aws:cloudwatch/eventRule:EventRule"
	eventTargetType       = "aws:cloudwatch/eventTarget:EventTarget"

	karpenterControllerRoleArn = "arn:aws:iam::111122223333:role/ops-karpenter-controller-role"
	karpenterNodeRoleArn       = "arn:aws:iam::111122223333:role/ops-cluster-karpenter-node"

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
	case nodeGroupType:
		outs["resources"] = resource.NewArrayProperty([]resource.PropertyValue{
			resource.NewObjectProperty(resource.PropertyMap{
				"autoscalingGroups": resource.NewArrayProperty([]resource.PropertyValue{
					resource.NewObjectProperty(resource.PropertyMap{
						"name": resource.NewStringProperty("eks-ops-nodes-asg"),
					}),
				}),
			}),
		})
	case queueType:
		outs["arn"] = resource.NewStringProperty("arn:aws:sqs:us-east-1:111122223333:" + outs["name"].StringValue())
		outs["url"] = resource.NewStringProperty("https://sqs.us-east-1.amazonaws.com/111122223333/" + outs["name"].StringValue())
	case nlbType:
		outs["dnsName"] = resource.NewStringProperty(args.Name + ".elb.example")
		outs["zoneId"] = resource.NewStringProperty("ZNLB")
	case tgType:
		outs["arn"] = resource.NewStringProperty("arn:aws:elasticloadbalancing:us-east-1:111122223333:targetgroup/" + args.Name + "/0123456789abcdef")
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

func stackConfig() map[string]string {
	return map[string]string{
		"aws:region":                        "us-east-1",
		"ops-cluster:eksInstanceType":       "m5.large",
		"ops-cluster:eksNodeCount":          "2",
		"ops-cluster:networkingStackRef":    "org/networking/ops",
		"ops-cluster:iamStackRef":           "org/ops-cluster-iam/ops",
		"ops-cluster:observabilityStackRef": "org/ops-cluster-observability/ops",
		"ops-cluster:dnsStackRef":           "org/dns/ops",
		"ops-cluster:argocdIdcInstanceArn":  "arn:aws:sso:::instance/ssoins-72232d93522832a8",
		"ops-cluster:argocdIdcRegion":       "us-east-1",
		"ops-cluster:argocdAdminGroupId":    "d4980448-70e1-70f7-be68-c0ba71b75f2f",
	}
}

// networkingOutputs mirrors what the ops networking stack exports.
func networkingOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"vpcId":            "ops-vpc_id",
		"vpcCidr":          "10.0.0.0/16",
		"publicSubnetIds":  []string{"ops-public-subnet-0_id", "ops-public-subnet-1_id"},
		"privateSubnetIds": []string{"ops-private-subnet-0_id", "ops-private-subnet-1_id"},
		"spokeVpcCidrs":    []string{"10.1.0.0/16", "10.2.0.0/16"},
	})
}

// dnsOutputs mirrors what the dns ops stack exports.
func dnsOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"internalZoneId":   "ZOPS",
		"internalZoneName": "ops.internal",
		"publicZoneId":     "ZOPSPUB",
		"publicZoneName":   "ops.adammertz.com",
	})
}

// iamOutputs mirrors what the ops-cluster-iam stack exports.
func iamOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"clusterRoleArn":             "arn:aws:iam::111122223333:role/ops-cluster-role",
		"nodeRoleArn":                "arn:aws:iam::111122223333:role/ops-node-role",
		"argocdCapabilityRoleArn":    opsCapabilityRoleArn,
		"externalSecretsRoleArn":     "arn:aws:iam::111122223333:role/ops-external-secrets-role",
		"karpenterControllerRoleArn": karpenterControllerRoleArn,
		"karpenterNodeRoleArn":       karpenterNodeRoleArn,
		"externalDnsRoleArn":         "arn:aws:iam::111122223333:role/ops-external-dns-role",
		"ebsCsiDriverRoleArn":        "arn:aws:iam::111122223333:role/ops-ebs-csi-driver-role",
	})
}

// observabilityOutputs mirrors what the ops-cluster-observability stack exports.
func observabilityOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"lokiRoleArn": "arn:aws:iam::111122223333:role/ops-loki-role",
	})
}

func objectOf(t *testing.T, v resource.PropertyValue) resource.PropertyMap {
	t.Helper()
	if !v.IsObject() {
		t.Fatalf("want object, got %v", v)
	}
	return v.ObjectValue()
}

func runStack(t *testing.T) []pulumi.MockResourceArgs {
	t.Helper()
	raw, err := json.Marshal(stackConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	m := &recordingMocks{stackOutputs: map[string]resource.PropertyMap{
		"networking-stack":    networkingOutputs(),
		"iam-stack":           iamOutputs(),
		"dns-stack":           dnsOutputs(),
		"observability-stack": observabilityOutputs(),
	}}
	if err := pulumi.RunErr(program, pulumi.WithMocks("ops-cluster", "ops", m)); err != nil {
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

func TestClusterIsPrivateWithPodIdentity(t *testing.T) {
	rs := runStack(t)

	clusters := ofType(rs, clusterType)
	if len(clusters) != 1 {
		t.Fatalf("want 1 cluster, got %d", len(clusters))
	}
	if got := input(clusters[0], "name").StringValue(); got != "ops-cluster" {
		t.Errorf("cluster name = %q, want ops-cluster", got)
	}
	if got := objectOf(t, input(clusters[0], "tags"))["ClusterRole"].StringValue(); got != "ops" {
		t.Errorf("ClusterRole tag = %q, want ops", got)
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
	if len(addons) != 4 {
		t.Fatalf("want 4 addons, got %d", len(addons))
	}
	addonNames := map[string]bool{}
	for _, a := range addons {
		addonNames[input(a, "addonName").StringValue()] = true
	}
	if !sameSet(addonNames, "eks-pod-identity-agent", "cert-manager", "aws-ebs-csi-driver", "coredns") {
		t.Errorf("addon names = %v, want eks-pod-identity-agent, cert-manager, aws-ebs-csi-driver and coredns", addonNames)
	}

	rules := withPrefix(ofType(rs, sgIngressType), "ops-api-ingress-")
	if len(rules) != 1 {
		t.Fatalf("want 1 API SG ingress rule, got %d", len(rules))
	}
	if got := input(rules[0], "cidrIpv4").StringValue(); got != "10.0.0.0/16" {
		t.Errorf("cidrIpv4 = %q, want 10.0.0.0/16", got)
	}
	if from, to := input(rules[0], "fromPort").NumberValue(), input(rules[0], "toPort").NumberValue(); from != 443 || to != 443 {
		t.Errorf("ports = %v-%v, want 443-443", from, to)
	}
}

func TestOpsEachClusterHasPublicAndInternalNlb(t *testing.T) {
	rs := runStack(t)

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
		r, ok := byName["ops-"+want.scheme+"-nlb"]
		if !ok {
			t.Fatalf("missing NLB ops-%s-nlb in %v", want.scheme, byName)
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
			"ops-" + want.subnetKind + "-subnet-0_id",
			"ops-" + want.subnetKind + "-subnet-1_id",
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
		if got := input(r, "targetType").StringValue(); got != "instance" {
			t.Errorf("%s targetType = %q, want instance", r.Name, got)
		}
		if got := input(r, "protocol").StringValue(); got != "TCP" {
			t.Errorf("%s protocol = %q, want TCP", r.Name, got)
		}
		if got := input(r, "preserveClientIp").StringValue(); got != "false" {
			t.Errorf("%s preserveClientIp = %q, want false", r.Name, got)
		}
	}
	wantTgPorts := map[string]float64{
		"ops-pub-http": 30080, "ops-pub-https": 30443,
		"ops-int-http": 31080, "ops-int-https": 31443,
	}
	for name, want := range wantTgPorts {
		if tgPorts[name] != want {
			t.Errorf("target group %s port = %v, want %v (all: %v)", name, tgPorts[name], want, tgPorts)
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
			name := "ops-" + s + "-" + l.suffix
			if listenerPorts[name] != l.port {
				t.Errorf("listener %s port = %v, want %v (all: %v)", name, listenerPorts[name], l.port, listenerPorts)
			}
		}
	}

	ingress := ofType(rs, sgIngressType)
	wantInternal := []string{"10.0.0.0/16", "10.1.0.0/16", "10.2.0.0/16"}
	if got := cidrSet(withPrefix(ingress, "ops-int-nlb-in-")); !sameSet(got, wantInternal...) {
		t.Errorf("internal NLB CIDRs = %v, want %v", got, wantInternal)
	}
	if got := cidrSet(withPrefix(ingress, "ops-pub-nlb-in-")); !sameSet(got, "0.0.0.0/0") {
		t.Errorf("public NLB CIDRs = %v, want only 0.0.0.0/0", got)
	}

	attachments := ofType(rs, asgAttachmentType)
	if len(attachments) != 4 {
		t.Fatalf("want 4 ASG attachments, got %d", len(attachments))
	}
	attByName := map[string]pulumi.MockResourceArgs{}
	for _, r := range attachments {
		attByName[r.Name] = r
	}
	for _, s := range []string{"pub", "int"} {
		for _, p := range []string{"http", "https"} {
			a, ok := attByName["ops-"+s+"-"+p+"-asg"]
			if !ok {
				t.Errorf("missing ASG attachment ops-%s-%s-asg", s, p)
				continue
			}
			if got := input(a, "autoscalingGroupName").StringValue(); got != "eks-ops-nodes-asg" {
				t.Errorf("%s autoscalingGroupName = %q, want eks-ops-nodes-asg", a.Name, got)
			}
			wantArn := "arn:aws:elasticloadbalancing:us-east-1:111122223333:targetgroup/ops-" + s + "-" + p + "/0123456789abcdef"
			if got := input(a, "lbTargetGroupArn").StringValue(); got != wantArn {
				t.Errorf("%s lbTargetGroupArn = %q, want %q", a.Name, got, wantArn)
			}
		}
	}

	portSet := func(rs []pulumi.MockResourceArgs) map[string]bool {
		out := map[string]bool{}
		for _, r := range rs {
			from, to := input(r, "fromPort").NumberValue(), input(r, "toPort").NumberValue()
			if from != to {
				t.Errorf("%s fromPort %v != toPort %v", r.Name, from, to)
			}
			out[fmt.Sprint(from)] = true
		}
		return out
	}
	egress := ofType(rs, sgEgressType)
	for _, c := range []struct {
		scheme string
		ports  []string
	}{
		{"pub", []string{"30080", "30443"}},
		{"int", []string{"31080", "31443"}},
	} {
		if got := portSet(withPrefix(ingress, "ops-"+c.scheme+"-nlb-to-nodes-")); !sameSet(got, c.ports...) {
			t.Errorf("%s node SG ingress ports = %v, want %v", c.scheme, got, c.ports)
		}
		if got := portSet(withPrefix(egress, "ops-"+c.scheme+"-nlb-out-")); !sameSet(got, c.ports...) {
			t.Errorf("%s NLB SG egress ports = %v, want %v", c.scheme, got, c.ports)
		}
	}

	if n := len(withPrefix(ofType(rs, podIdentityType), "ops-lbc")); n != 0 {
		t.Errorf("want no ops-lbc pod identity associations, got %d", n)
	}
}

func TestClusterArnSsmParameter(t *testing.T) {
	rs := runStack(t)
	params := ofType(rs, ssmParamType)
	if len(params) != 1 {
		t.Fatalf("want 1 SSM parameter, got %d", len(params))
	}
	p := params[0]
	if got := input(p, "name").StringValue(); got != "/ops-cluster/arn" {
		t.Errorf("name = %q, want /ops-cluster/arn", got)
	}
	if got := input(p, "type").StringValue(); got != "String" {
		t.Errorf("type = %q, want String", got)
	}
	want := "arn:aws:eks:us-east-1:111122223333:cluster/ops-cluster"
	if got := input(p, "insecureValue").StringValue(); got != want {
		t.Errorf("insecureValue = %q, want %q", got, want)
	}
	if !input(p, "value").IsNull() {
		t.Errorf("value must be unset so the ARN is not stored as a secret")
	}
}

func TestOpsArgoCdCapability(t *testing.T) {
	rs := runStack(t)

	caps := ofType(rs, capabilityType)
	if len(caps) != 1 {
		t.Fatalf("want 1 capability, got %d", len(caps))
	}
	c := caps[0]
	if got := input(c, "type").StringValue(); got != "ARGOCD" {
		t.Errorf("type = %q, want ARGOCD", got)
	}
	if got := input(c, "capabilityName").StringValue(); got != "argocd" {
		t.Errorf("capabilityName = %q, want argocd", got)
	}
	if got := input(c, "roleArn").StringValue(); got != opsCapabilityRoleArn {
		t.Errorf("roleArn = %q, want %q", got, opsCapabilityRoleArn)
	}
	if got := input(c, "deletePropagationPolicy").StringValue(); got != "RETAIN" {
		t.Errorf("deletePropagationPolicy = %q, want RETAIN", got)
	}

	argo := objectOf(t, objectOf(t, input(c, "configuration"))["argoCd"])
	if got := argo["namespace"].StringValue(); got != "argocd" {
		t.Errorf("namespace = %q, want argocd", got)
	}
	idc := objectOf(t, argo["awsIdc"])
	if got := idc["idcInstanceArn"].StringValue(); got != "arn:aws:sso:::instance/ssoins-72232d93522832a8" {
		t.Errorf("idcInstanceArn = %q", got)
	}
	mappings := argo["rbacRoleMappings"].ArrayValue()
	if len(mappings) != 1 {
		t.Fatalf("want 1 rbac mapping, got %d", len(mappings))
	}
	m := objectOf(t, mappings[0])
	if got := m["role"].StringValue(); got != "ADMIN" {
		t.Errorf("role = %q, want ADMIN", got)
	}
	ids := m["identities"].ArrayValue()
	if len(ids) != 1 {
		t.Fatalf("want 1 identity, got %d", len(ids))
	}
	id := objectOf(t, ids[0])
	if got := id["id"].StringValue(); got != "d4980448-70e1-70f7-be68-c0ba71b75f2f" {
		t.Errorf("identity id = %q", got)
	}
	if got := id["type"].StringValue(); got != "SSO_GROUP" {
		t.Errorf("identity type = %q, want SSO_GROUP", got)
	}

	assocs := ofType(rs, accessPolicyAssocType)
	if len(assocs) != 1 {
		t.Fatalf("want 1 access policy association, got %d", len(assocs))
	}
	if got := input(assocs[0], "policyArn").StringValue(); got != clusterAdminPolicy {
		t.Errorf("policyArn = %q, want %q", got, clusterAdminPolicy)
	}
	if got := objectOf(t, input(assocs[0], "accessScope"))["type"].StringValue(); got != "cluster" {
		t.Errorf("accessScope.type = %q, want cluster", got)
	}
	if got := input(assocs[0], "principalArn").StringValue(); got != opsCapabilityRoleArn {
		t.Errorf("association principalArn = %q, want %q", got, opsCapabilityRoleArn)
	}
}

func TestOpsExternalSecretsPodIdentity(t *testing.T) {
	rs := runStack(t)
	if n := len(ofType(rs, podIdentityType)); n != 4 {
		t.Fatalf("want 4 pod identity associations (external-secrets, external-dns, karpenter, loki), got %d", n)
	}
	pias := withPrefix(ofType(rs, podIdentityType), "ops-external-secrets-pod-identity")
	if len(pias) != 1 {
		t.Fatalf("want 1 external-secrets pod identity association, got %d", len(pias))
	}
	checks := map[string]string{
		"namespace":      "external-secrets",
		"serviceAccount": "external-secrets",
		"roleArn":        "arn:aws:iam::111122223333:role/ops-external-secrets-role",
		"clusterName":    "ops-cluster",
	}
	for key, want := range checks {
		if got := input(pias[0], key).StringValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestOpsExternalDnsPodIdentity(t *testing.T) {
	rs := runStack(t)
	pias := withPrefix(ofType(rs, podIdentityType), "ops-external-dns-pod-identity")
	if len(pias) != 1 {
		t.Fatalf("want 1 external-dns pod identity association, got %d", len(pias))
	}
	checks := map[string]string{
		"namespace":      "external-dns",
		"serviceAccount": "external-dns",
		"roleArn":        "arn:aws:iam::111122223333:role/ops-external-dns-role",
		"clusterName":    "ops-cluster",
	}
	for key, want := range checks {
		if got := input(pias[0], key).StringValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestOpsLokiPodIdentity(t *testing.T) {
	rs := runStack(t)
	pias := withPrefix(ofType(rs, podIdentityType), "ops-loki-pod-identity")
	if len(pias) != 1 {
		t.Fatalf("want 1 loki pod identity association, got %d", len(pias))
	}
	checks := map[string]string{
		"namespace":      "monitoring",
		"serviceAccount": "loki",
		"roleArn":        "arn:aws:iam::111122223333:role/ops-loki-role",
		"clusterName":    "ops-cluster",
	}
	for key, want := range checks {
		if got := input(pias[0], key).StringValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestOpsEbsCsiDriverAddon(t *testing.T) {
	rs := runStack(t)
	addons := withPrefix(ofType(rs, addonType), "ops-ebs-csi-driver")
	if len(addons) != 1 {
		t.Fatalf("want 1 ebs-csi-driver addon, got %d", len(addons))
	}
	if got := input(addons[0], "addonName").StringValue(); got != "aws-ebs-csi-driver" {
		t.Errorf("addonName = %q, want aws-ebs-csi-driver", got)
	}
	if !input(addons[0], "addonVersion").IsNull() {
		t.Errorf("addonVersion is set, want unset (default for cluster version)")
	}
	raw := input(addons[0], "configurationValues").StringValue()
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Errorf("configurationValues %q: %v", raw, err)
	} else {
		want := map[string]any{"controller": map[string]any{"nodeSelector": map[string]any{"workload": "infrastructure"}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("configurationValues = %s, want controller nodeSelector pinned to infrastructure", raw)
		}
	}
	assocs := input(addons[0], "podIdentityAssociations")
	if !assocs.IsArray() || len(assocs.ArrayValue()) != 1 {
		t.Fatalf("podIdentityAssociations = %v, want exactly one entry", assocs)
	}
	a := objectOf(t, assocs.ArrayValue()[0])
	if got := a["serviceAccount"].StringValue(); got != "ebs-csi-controller-sa" {
		t.Errorf("serviceAccount = %q, want ebs-csi-controller-sa", got)
	}
	if got := a["roleArn"].StringValue(); got != "arn:aws:iam::111122223333:role/ops-ebs-csi-driver-role" {
		t.Errorf("roleArn = %q", got)
	}
}

func TestOpsDnsRecords(t *testing.T) {
	rs := runStack(t)
	if n := len(ofType(rs, "aws:route53/zone:Zone")); n != 0 {
		t.Errorf("ops-cluster stack creates %d zones, want 0 (owned by the dns project)", n)
	}
	recs := ofType(rs, "aws:route53/record:Record")
	if len(recs) != 3 {
		t.Fatalf("want 3 route53 records, got %d", len(recs))
	}
	byName := map[string]pulumi.MockResourceArgs{}
	for _, r := range recs {
		byName[input(r, "name").StringValue()] = r
	}
	for _, c := range []struct{ name, zoneId, scheme string }{
		{"*.ops.internal", "ZOPS", "-int-"},
		{"apps.nlb.ops.internal", "ZOPS", "-int-"},
		{"apps.nlb.ops.adammertz.com", "ZOPSPUB", "-pub-"},
	} {
		r, ok := byName[c.name]
		if !ok {
			t.Errorf("missing record %q", c.name)
			continue
		}
		if got := input(r, "type").StringValue(); got != "A" {
			t.Errorf("%s type = %q, want A", c.name, got)
		}
		if got := input(r, "zoneId").StringValue(); got != c.zoneId {
			t.Errorf("%s zoneId = %q, want %q", c.name, got, c.zoneId)
		}
		aliases := input(r, "aliases")
		if !aliases.IsArray() || len(aliases.ArrayValue()) != 1 {
			t.Errorf("%s aliases = %v, want exactly one", c.name, aliases)
			continue
		}
		alias := objectOf(t, aliases.ArrayValue()[0])
		if got := alias["zoneId"].StringValue(); got != "ZNLB" {
			t.Errorf("%s alias zoneId = %q, want ZNLB", c.name, got)
		}
		an := alias["name"].StringValue()
		if !strings.HasSuffix(an, ".elb.example") || !strings.Contains(an, c.scheme) {
			t.Errorf("%s alias name = %q, want NLB containing %q", c.name, an, c.scheme)
		}
	}
}

func TestOpsNodeGroupInfrastructureLabel(t *testing.T) {
	rs := runStack(t)
	ngs := ofType(rs, nodeGroupType)
	if len(ngs) != 1 {
		t.Fatalf("want 1 node group, got %d", len(ngs))
	}
	labels := objectOf(t, input(ngs[0], "labels"))
	if len(labels) != 1 || labels["workload"].StringValue() != "infrastructure" {
		t.Errorf("labels = %v, want exactly {workload: infrastructure}", labels)
	}
}

func TestOpsKarpenter(t *testing.T) {
	rs := runStack(t)
	const queueArn = "arn:aws:sqs:us-east-1:111122223333:ops-cluster-karpenter"

	pias := withPrefix(ofType(rs, podIdentityType), "ops-karpenter-pod-identity")
	if len(pias) != 1 {
		t.Fatalf("want 1 karpenter pod identity association, got %d", len(pias))
	}
	for key, want := range map[string]string{
		"namespace":      "kube-system",
		"serviceAccount": "karpenter",
		"roleArn":        karpenterControllerRoleArn,
		"clusterName":    "ops-cluster",
	} {
		if got := input(pias[0], key).StringValue(); got != want {
			t.Errorf("pia %s = %q, want %q", key, got, want)
		}
	}

	entries := ofType(rs, accessEntryType)
	if len(entries) != 1 {
		t.Fatalf("want 1 access entry, got %d", len(entries))
	}
	if got := input(entries[0], "type").StringValue(); got != "EC2_LINUX" {
		t.Errorf("access entry type = %q", got)
	}
	if got := input(entries[0], "principalArn").StringValue(); got != karpenterNodeRoleArn {
		t.Errorf("access entry principalArn = %q", got)
	}

	queues := ofType(rs, queueType)
	if len(queues) != 1 {
		t.Fatalf("want 1 queue, got %d", len(queues))
	}
	if got := input(queues[0], "name").StringValue(); got != "ops-cluster-karpenter" {
		t.Errorf("queue name = %q", got)
	}
	if got := input(queues[0], "messageRetentionSeconds").NumberValue(); got != 300 {
		t.Errorf("messageRetentionSeconds = %v", got)
	}
	if !input(queues[0], "sqsManagedSseEnabled").BoolValue() {
		t.Error("sqsManagedSseEnabled = false")
	}

	qps := ofType(rs, queuePolicyType)
	if len(qps) != 1 {
		t.Fatalf("want 1 queue policy, got %d", len(qps))
	}
	var doc struct {
		Statement []struct {
			Effect    string
			Principal any
			Action    string
			Resource  string
		}
	}
	if err := json.Unmarshal([]byte(input(qps[0], "policy").StringValue()), &doc); err != nil {
		t.Fatalf("queue policy json: %v", err)
	}
	found := false
	for _, s := range doc.Statement {
		pm, _ := s.Principal.(map[string]any)
		svc, _ := pm["Service"].([]any)
		for _, p := range svc {
			if s.Effect == "Allow" && s.Action == "sqs:SendMessage" && s.Resource == queueArn && p == "events.amazonaws.com" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("no Allow sqs:SendMessage for events.amazonaws.com on %s in %+v", queueArn, doc)
	}

	var detailTypes []string
	for _, r := range ofType(rs, eventRuleType) {
		var p map[string][]string
		if err := json.Unmarshal([]byte(input(r, "eventPattern").StringValue()), &p); err != nil {
			t.Fatalf("event pattern: %v", err)
		}
		detailTypes = append(detailTypes, p["detail-type"]...)
	}
	wantTypes := []string{
		"AWS Health Event",
		"EC2 Spot Instance Interruption Warning",
		"EC2 Instance Rebalance Recommendation",
		"EC2 Instance State-change Notification",
		"EC2 Capacity Reservation Instance Interruption Warning",
	}
	if strings.Join(detailTypes, "|") != strings.Join(wantTypes, "|") {
		t.Errorf("detail-types = %v, want %v", detailTypes, wantTypes)
	}

	targets := ofType(rs, eventTargetType)
	if len(targets) != 5 {
		t.Fatalf("want 5 event targets, got %d", len(targets))
	}
	for _, tg := range targets {
		if got := input(tg, "arn").StringValue(); got != queueArn {
			t.Errorf("target arn = %q, want %q", got, queueArn)
		}
	}
}

func TestOpsCertManagerAddon(t *testing.T) {
	rs := runStack(t)
	addons := withPrefix(ofType(rs, addonType), "ops-cert-manager")
	if len(addons) != 1 {
		t.Fatalf("want 1 cert-manager addon, got %d", len(addons))
	}
	checks := map[string]string{
		"addonName":                "cert-manager",
		"clusterName":              "ops-cluster",
		"resolveConflictsOnCreate": "OVERWRITE",
		"resolveConflictsOnUpdate": "OVERWRITE",
	}
	for key, want := range checks {
		if got := input(addons[0], key).StringValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if !input(addons[0], "addonVersion").IsNull() {
		t.Errorf("addonVersion is set, want unset (default for cluster version)")
	}

	raw := input(addons[0], "configurationValues").StringValue()
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Errorf("configurationValues %q: %v", raw, err)
	} else {
		sel := map[string]any{"nodeSelector": map[string]any{"workload": "infrastructure"}}
		want := map[string]any{
			"nodeSelector": map[string]any{"workload": "infrastructure"},
			"cainjector":   sel,
			"webhook":      sel,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("configurationValues = %s, want nodeSelector pinned for controller, cainjector and webhook", raw)
		}
	}

	agents := withPrefix(ofType(rs, addonType), "ops-pod-identity-agent")
	if len(agents) != 1 {
		t.Fatalf("want 1 pod-identity-agent addon, got %d", len(agents))
	}
	if !input(agents[0], "configurationValues").IsNull() {
		t.Errorf("pod-identity-agent configurationValues is set, want unset (DaemonSet)")
	}
}

func TestOpsCorednsAddon(t *testing.T) {
	rs := runStack(t)
	addons := withPrefix(ofType(rs, addonType), "ops-coredns")
	if len(addons) != 1 {
		t.Fatalf("want 1 coredns addon, got %d", len(addons))
	}
	checks := map[string]string{
		"addonName":                "coredns",
		"clusterName":              "ops-cluster",
		"resolveConflictsOnCreate": "OVERWRITE",
		"resolveConflictsOnUpdate": "OVERWRITE",
	}
	for key, want := range checks {
		if got := input(addons[0], key).StringValue(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if !input(addons[0], "addonVersion").IsNull() {
		t.Errorf("addonVersion is set, want unset (default for cluster version)")
	}

	raw := input(addons[0], "configurationValues").StringValue()
	const wantJSON = `{"replicaCount":2,"nodeSelector":{"workload":"infrastructure"},"podDisruptionBudget":{"enabled":true,"maxUnavailable":1},"topologySpreadConstraints":[{"maxSkew":1,"topologyKey":"topology.kubernetes.io/zone","whenUnsatisfiable":"DoNotSchedule","labelSelector":{"matchLabels":{"k8s-app":"kube-dns"}}}]}`
	var got, want map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("configurationValues %q: %v", raw, err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("configurationValues = %s, want %s", raw, wantJSON)
	}
}

func TestClusterUsesExternalIamRoles(t *testing.T) {
	rs := runStack(t)

	if n := len(ofType(rs, iamRoleType)); n != 0 {
		t.Errorf("ops-cluster stack creates %d IAM roles, want 0", n)
	}
	clusters := ofType(rs, clusterType)
	if got := input(clusters[0], "roleArn").StringValue(); got != "arn:aws:iam::111122223333:role/ops-cluster-role" {
		t.Errorf("cluster roleArn = %q", got)
	}
	nodeGroups := ofType(rs, nodeGroupType)
	if len(nodeGroups) != 1 {
		t.Fatalf("want 1 node group, got %d", len(nodeGroups))
	}
	if got := input(nodeGroups[0], "nodeRoleArn").StringValue(); got != "arn:aws:iam::111122223333:role/ops-node-role" {
		t.Errorf("nodeRoleArn = %q", got)
	}
	if n := len(ofType(rs, "aws:iam/rolePolicy:RolePolicy")); n != 0 {
		t.Errorf("ops-cluster stack creates %d inline role policies, want 0", n)
	}
}

func TestOpsStackReferences(t *testing.T) {
	rs := runStack(t)

	var refs []string
	for _, r := range ofType(rs, stackRefType) {
		refs = append(refs, r.Name)
	}
	if !sameSet(map[string]bool{"networking-stack": true, "iam-stack": true, "dns-stack": true, "observability-stack": true}, refs...) || len(refs) != 4 {
		t.Errorf("stack references = %v, want exactly networking-stack, iam-stack, dns-stack and observability-stack", refs)
	}
}

func TestRejectsAppStacks(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"aws:region": "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			err := pulumi.RunErr(program, pulumi.WithMocks("ops-cluster", stack, &recordingMocks{}))
			if err == nil || !strings.Contains(err.Error(), "unknown stack: "+stack) {
				t.Errorf("err = %v, want unknown stack: %s", err, stack)
			}
		})
	}
}

func TestToStringRejectsMissingOutput(t *testing.T) {
	if _, err := toString("nodeRoleArn", nil); err == nil {
		t.Errorf("toString(nil) returned no error")
	}
	if got, err := toString("nodeRoleArn", "arn"); err != nil || got != "arn" {
		t.Errorf("toString(string) = %q, %v", got, err)
	}
}
