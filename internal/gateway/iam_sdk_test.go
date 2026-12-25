// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

const (
	trustDoc  = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":"sts:AssumeRole"}]}`
	policyDoc = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}`
	adminARN  = "arn:aws:iam::aws:policy/AdministratorAccess"
)

// decoded is a policy document as IAM returns it, percent-decoded.
func decoded(t *testing.T, doc *string) string {
	t.Helper()
	out, err := url.QueryUnescape(aws.ToString(doc))
	if err != nil {
		t.Fatalf("document %q is not percent-encoded: %v", aws.ToString(doc), err)
	}
	return out
}

func TestIAMUsersGroupsAndKeys(t *testing.T) {
	cfg, _ := setup(t)
	c := iam.NewFromConfig(cfg)

	u := must(c.CreateUser(ctx, &iam.CreateUserInput{
		UserName: aws.String("alice"), Path: aws.String("/eng/"),
		Tags: []iamtypes.Tag{{Key: aws.String("team"), Value: aws.String("core")}},
	}))(t).User
	if *u.Arn != "arn:aws:iam::000000000000:user/eng/alice" || !strings.HasPrefix(*u.UserId, "AIDA") ||
		len(*u.UserId) != 21 || len(u.Tags) != 1 {
		t.Fatalf("created user = %+v", u)
	}
	_, err := c.CreateUser(ctx, &iam.CreateUserInput{UserName: aws.String("alice")})
	wantCode(t, err, "EntityAlreadyExists")
	_, err = c.CreateUser(ctx, &iam.CreateUserInput{UserName: aws.String("bad name!")})
	wantCode(t, err, "ValidationError")
	_, err = c.GetUser(ctx, &iam.GetUserInput{UserName: aws.String("nobody")})
	var nse *iamtypes.NoSuchEntityException
	if !errors.As(err, &nse) {
		t.Fatalf("GetUser(nobody) = %v, want a NoSuchEntityException", err)
	}
	root := must(c.GetUser(ctx, &iam.GetUserInput{}))(t).User
	if *root.Arn != "arn:aws:iam::000000000000:root" {
		t.Fatalf("caller = %s", *root.Arn)
	}

	// Pagination, with the SDK's own paginator.
	for _, n := range []string{"bob", "carol", "dave"} {
		must(c.CreateUser(ctx, &iam.CreateUserInput{UserName: aws.String(n)}))(t)
	}
	var names []string
	for p := iam.NewListUsersPaginator(c, &iam.ListUsersInput{MaxItems: aws.Int32(3)}); p.HasMorePages(); {
		for _, u := range must(p.NextPage(ctx))(t).Users {
			names = append(names, *u.UserName)
		}
	}
	if !slices.Equal(names, []string{"alice", "bob", "carol", "dave"}) {
		t.Fatalf("listed users = %v", names)
	}
	eng := must(c.ListUsers(ctx, &iam.ListUsersInput{PathPrefix: aws.String("/eng/")}))(t).Users
	if len(eng) != 1 || *eng[0].UserName != "alice" {
		t.Fatalf("users under /eng/ = %v", eng)
	}

	// Access keys.
	k := must(c.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String("alice")}))(t).AccessKey
	if !strings.HasPrefix(*k.AccessKeyId, "AKIA") || len(*k.SecretAccessKey) != 40 ||
		k.Status != iamtypes.StatusTypeActive {
		t.Fatalf("access key = %+v", k)
	}
	must(c.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String("alice")}))(t)
	_, err = c.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String("alice")})
	wantCode(t, err, "LimitExceeded")
	must(c.UpdateAccessKey(ctx, &iam.UpdateAccessKeyInput{
		UserName: aws.String("alice"), AccessKeyId: k.AccessKeyId, Status: iamtypes.StatusTypeInactive,
	}))(t)
	keys := must(c.ListAccessKeys(ctx, &iam.ListAccessKeysInput{UserName: aws.String("alice")}))(t).AccessKeyMetadata
	if len(keys) != 2 || keys[0].Status != iamtypes.StatusTypeInactive {
		t.Fatalf("access keys = %+v", keys)
	}

	// Groups.
	must(c.CreateGroup(ctx, &iam.CreateGroupInput{GroupName: aws.String("devs")}))(t)
	must(c.AddUserToGroup(ctx, &iam.AddUserToGroupInput{GroupName: aws.String("devs"), UserName: aws.String("alice")}))(t)
	g := must(c.GetGroup(ctx, &iam.GetGroupInput{GroupName: aws.String("devs")}))(t)
	if len(g.Users) != 1 || *g.Users[0].UserName != "alice" {
		t.Fatalf("group members = %+v", g.Users)
	}
	ug := must(c.ListGroupsForUser(ctx, &iam.ListGroupsForUserInput{UserName: aws.String("alice")}))(t).Groups
	if len(ug) != 1 || *ug[0].GroupName != "devs" {
		t.Fatalf("alice's groups = %+v", ug)
	}

	// A user with keys and groups cannot be deleted until they are gone.
	_, err = c.DeleteUser(ctx, &iam.DeleteUserInput{UserName: aws.String("alice")})
	wantCode(t, err, "DeleteConflict")
	_, err = c.DeleteGroup(ctx, &iam.DeleteGroupInput{GroupName: aws.String("devs")})
	wantCode(t, err, "DeleteConflict")

	// Renaming keeps the memberships.
	must(c.UpdateUser(ctx, &iam.UpdateUserInput{UserName: aws.String("alice"), NewUserName: aws.String("alicia")}))(t)
	g = must(c.GetGroup(ctx, &iam.GetGroupInput{GroupName: aws.String("devs")}))(t)
	if *g.Users[0].UserName != "alicia" || !strings.HasSuffix(*g.Users[0].Arn, ":user/eng/alicia") {
		t.Fatalf("after rename, group members = %+v", g.Users)
	}
	for _, md := range must(c.ListAccessKeys(ctx, &iam.ListAccessKeysInput{UserName: aws.String("alicia")}))(t).AccessKeyMetadata {
		must(
			c.DeleteAccessKey(ctx, &iam.DeleteAccessKeyInput{UserName: aws.String("alicia"), AccessKeyId: md.AccessKeyId}),
		)(
			t,
		)
	}
	must(
		c.RemoveUserFromGroup(
			ctx,
			&iam.RemoveUserFromGroupInput{GroupName: aws.String("devs"), UserName: aws.String("alicia")},
		),
	)(
		t,
	)
	must(c.DeleteUser(ctx, &iam.DeleteUserInput{UserName: aws.String("alicia")}))(t)
	must(c.DeleteGroup(ctx, &iam.DeleteGroupInput{GroupName: aws.String("devs")}))(t)
}

func TestIAMRolesAndInstanceProfiles(t *testing.T) {
	cfg, _ := setup(t)
	c := iam.NewFromConfig(cfg)

	ro := must(c.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName: aws.String("app"), AssumeRolePolicyDocument: aws.String(trustDoc),
		Description: aws.String("the app"), MaxSessionDuration: aws.Int32(7200),
	}))(t).Role
	if *ro.Arn != "arn:aws:iam::000000000000:role/app" || !strings.HasPrefix(*ro.RoleId, "AROA") ||
		*ro.MaxSessionDuration != 7200 {
		t.Fatalf("created role = %+v", ro)
	}
	got := must(c.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String("app")}))(t).Role
	if decoded(t, got.AssumeRolePolicyDocument) != trustDoc || *got.Description != "the app" {
		t.Fatalf("role = %+v", got)
	}
	_, err := c.CreateRole(
		ctx,
		&iam.CreateRoleInput{RoleName: aws.String("broken"), AssumeRolePolicyDocument: aws.String("{not json")},
	)
	wantCode(t, err, "MalformedPolicyDocument")

	must(
		c.UpdateAssumeRolePolicy(
			ctx,
			&iam.UpdateAssumeRolePolicyInput{RoleName: aws.String("app"), PolicyDocument: aws.String(policyDoc)},
		),
	)(
		t,
	)
	must(c.UpdateRole(ctx, &iam.UpdateRoleInput{RoleName: aws.String("app"), MaxSessionDuration: aws.Int32(3600)}))(t)
	got = must(c.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String("app")}))(t).Role
	if decoded(t, got.AssumeRolePolicyDocument) != policyDoc || *got.MaxSessionDuration != 3600 ||
		*got.Description != "the app" {
		t.Fatalf("updated role = %+v", got)
	}

	must(c.TagRole(ctx, &iam.TagRoleInput{RoleName: aws.String("app"), Tags: []iamtypes.Tag{
		{Key: aws.String("env"), Value: aws.String("dev")}, {Key: aws.String("owner"), Value: aws.String("me")},
	}}))(t)
	must(c.UntagRole(ctx, &iam.UntagRoleInput{RoleName: aws.String("app"), TagKeys: []string{"owner"}}))(t)
	tags := must(c.ListRoleTags(ctx, &iam.ListRoleTagsInput{RoleName: aws.String("app")}))(t).Tags
	if len(tags) != 1 || *tags[0].Key != "env" {
		t.Fatalf("role tags = %+v", tags)
	}

	ip := must(
		c.CreateInstanceProfile(ctx, &iam.CreateInstanceProfileInput{InstanceProfileName: aws.String("app-ip")}),
	)(
		t,
	).InstanceProfile
	if *ip.Arn != "arn:aws:iam::000000000000:instance-profile/app-ip" || len(ip.Roles) != 0 {
		t.Fatalf("instance profile = %+v", ip)
	}
	must(
		c.AddRoleToInstanceProfile(
			ctx,
			&iam.AddRoleToInstanceProfileInput{InstanceProfileName: aws.String("app-ip"), RoleName: aws.String("app")},
		),
	)(
		t,
	)
	_, err = c.AddRoleToInstanceProfile(
		ctx,
		&iam.AddRoleToInstanceProfileInput{InstanceProfileName: aws.String("app-ip"), RoleName: aws.String("app")},
	)
	wantCode(t, err, "LimitExceeded")
	ips := must(
		c.ListInstanceProfilesForRole(ctx, &iam.ListInstanceProfilesForRoleInput{RoleName: aws.String("app")}),
	)(
		t,
	).InstanceProfiles
	if len(ips) != 1 || len(ips[0].Roles) != 1 || *ips[0].Roles[0].RoleName != "app" {
		t.Fatalf("profiles for role = %+v", ips)
	}
	_, err = c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: aws.String("app")})
	wantCode(t, err, "DeleteConflict")
	_, err = c.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{InstanceProfileName: aws.String("app-ip")})
	wantCode(t, err, "DeleteConflict")
	must(
		c.RemoveRoleFromInstanceProfile(
			ctx,
			&iam.RemoveRoleFromInstanceProfileInput{InstanceProfileName: aws.String("app-ip"), RoleName: aws.String("app")},
		),
	)(
		t,
	)
	must(c.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{InstanceProfileName: aws.String("app-ip")}))(t)
	must(c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: aws.String("app")}))(t)
	if roles := must(c.ListRoles(ctx, &iam.ListRolesInput{}))(t).Roles; len(roles) != 0 {
		t.Fatalf("roles after delete = %+v", roles)
	}
}

func TestIAMPolicies(t *testing.T) {
	cfg, _ := setup(t)
	c := iam.NewFromConfig(cfg)

	must(
		c.CreateRole(ctx, &iam.CreateRoleInput{RoleName: aws.String("app"), AssumeRolePolicyDocument: aws.String(trustDoc)}),
	)(
		t,
	)
	must(c.CreateUser(ctx, &iam.CreateUserInput{UserName: aws.String("ops")}))(t)

	p := must(c.CreatePolicy(ctx, &iam.CreatePolicyInput{
		PolicyName: aws.String("read"), Path: aws.String("/app/"), PolicyDocument: aws.String(policyDoc),
		Description: aws.String("reads"),
	}))(t).Policy
	if *p.Arn != "arn:aws:iam::000000000000:policy/app/read" || *p.DefaultVersionId != "v1" ||
		!strings.HasPrefix(*p.PolicyId, "ANPA") {
		t.Fatalf("created policy = %+v", p)
	}
	_, err := c.CreatePolicy(
		ctx,
		&iam.CreatePolicyInput{
			PolicyName:     aws.String("read"),
			Path:           aws.String("/app/"),
			PolicyDocument: aws.String(policyDoc),
		},
	)
	wantCode(t, err, "EntityAlreadyExists")
	_, err = c.CreatePolicy(
		ctx,
		&iam.CreatePolicyInput{PolicyName: aws.String("x"), PolicyDocument: aws.String(`{"Version":"2012-10-17"}`)},
	)
	wantCode(t, err, "MalformedPolicyDocument")

	// Versions: up to five, newest listed first, the default undeletable.
	for range 4 {
		must(
			c.CreatePolicyVersion(ctx, &iam.CreatePolicyVersionInput{PolicyArn: p.Arn, PolicyDocument: aws.String(policyDoc)}),
		)(
			t,
		)
	}
	_, err = c.CreatePolicyVersion(
		ctx,
		&iam.CreatePolicyVersionInput{PolicyArn: p.Arn, PolicyDocument: aws.String(policyDoc)},
	)
	wantCode(t, err, "LimitExceeded")
	vs := must(c.ListPolicyVersions(ctx, &iam.ListPolicyVersionsInput{PolicyArn: p.Arn}))(t).Versions
	if len(vs) != 5 || *vs[0].VersionId != "v5" || !vs[4].IsDefaultVersion {
		t.Fatalf("versions = %+v", vs)
	}
	must(
		c.SetDefaultPolicyVersion(ctx, &iam.SetDefaultPolicyVersionInput{PolicyArn: p.Arn, VersionId: aws.String("v3")}),
	)(
		t,
	)
	_, err = c.DeletePolicyVersion(ctx, &iam.DeletePolicyVersionInput{PolicyArn: p.Arn, VersionId: aws.String("v3")})
	wantCode(t, err, "DeleteConflict")
	v := must(
		c.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{PolicyArn: p.Arn, VersionId: aws.String("v3")}),
	)(
		t,
	).PolicyVersion
	if !v.IsDefaultVersion || decoded(t, v.Document) != policyDoc {
		t.Fatalf("version v3 = %+v", v)
	}

	// Attaching: local and AWS managed, counted, and listed both ways.
	must(c.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{RoleName: aws.String("app"), PolicyArn: p.Arn}))(t)
	must(
		c.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{RoleName: aws.String("app"), PolicyArn: aws.String(adminARN)}),
	)(
		t,
	)
	must(c.AttachUserPolicy(ctx, &iam.AttachUserPolicyInput{UserName: aws.String("ops"), PolicyArn: p.Arn}))(t)
	_, err = c.AttachRolePolicy(
		ctx,
		&iam.AttachRolePolicyInput{
			RoleName:  aws.String("app"),
			PolicyArn: aws.String("arn:aws:iam::000000000000:policy/none"),
		},
	)
	wantCode(t, err, "NoSuchEntity")
	att := must(
		c.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String("app")}),
	)(
		t,
	).AttachedPolicies
	if len(att) != 2 || *att[0].PolicyName != "read" || *att[1].PolicyName != "AdministratorAccess" {
		t.Fatalf("attached = %+v", att)
	}
	if n := *must(c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: p.Arn}))(t).Policy.AttachmentCount; n != 2 {
		t.Fatalf("attachment count = %d", n)
	}
	admin := must(c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(adminARN)}))(t).Policy
	if *admin.PolicyName != "AdministratorAccess" || *admin.AttachmentCount != 1 {
		t.Fatalf("AWS managed policy = %+v", admin)
	}
	ents := must(c.ListEntitiesForPolicy(ctx, &iam.ListEntitiesForPolicyInput{PolicyArn: p.Arn}))(t)
	if len(ents.PolicyRoles) != 1 || len(ents.PolicyUsers) != 1 || len(ents.PolicyGroups) != 0 {
		t.Fatalf("entities = %+v", ents)
	}
	attachedOnly := must(
		c.ListPolicies(ctx, &iam.ListPoliciesInput{Scope: iamtypes.PolicyScopeTypeLocal, OnlyAttached: true}),
	)(
		t,
	).Policies
	if len(attachedOnly) != 1 {
		t.Fatalf("attached local policies = %+v", attachedOnly)
	}

	_, err = c.DeletePolicy(ctx, &iam.DeletePolicyInput{PolicyArn: p.Arn})
	wantCode(t, err, "DeleteConflict")
	_, err = c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: aws.String("app")})
	wantCode(t, err, "DeleteConflict")

	// Inline policies.
	must(
		c.PutRolePolicy(
			ctx,
			&iam.PutRolePolicyInput{
				RoleName:       aws.String("app"),
				PolicyName:     aws.String("inline"),
				PolicyDocument: aws.String(policyDoc),
			},
		),
	)(
		t,
	)
	rp := must(
		c.GetRolePolicy(ctx, &iam.GetRolePolicyInput{RoleName: aws.String("app"), PolicyName: aws.String("inline")}),
	)(
		t,
	)
	if *rp.RoleName != "app" || *rp.PolicyName != "inline" || decoded(t, rp.PolicyDocument) != policyDoc {
		t.Fatalf("inline policy = %+v", rp)
	}
	pn := must(c.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: aws.String("app")}))(t).PolicyNames
	if !slices.Equal(pn, []string{"inline"}) {
		t.Fatalf("inline names = %v", pn)
	}
	_, err = c.GetUserPolicy(ctx, &iam.GetUserPolicyInput{UserName: aws.String("ops"), PolicyName: aws.String("inline")})
	wantCode(t, err, "NoSuchEntity")

	// Tear down in the order IAM insists on.
	must(
		c.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: aws.String("app"), PolicyName: aws.String("inline")}),
	)(
		t,
	)
	for _, arn := range []string{*p.Arn, adminARN} {
		must(c.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: aws.String("app"), PolicyArn: aws.String(arn)}))(t)
	}
	_, err = c.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: aws.String("app"), PolicyArn: p.Arn})
	wantCode(t, err, "NoSuchEntity")
	must(c.DetachUserPolicy(ctx, &iam.DetachUserPolicyInput{UserName: aws.String("ops"), PolicyArn: p.Arn}))(t)
	_, err = c.DeletePolicy(ctx, &iam.DeletePolicyInput{PolicyArn: p.Arn})
	wantCode(t, err, "DeleteConflict") // non-default versions remain
	for _, id := range []string{"v1", "v2", "v4", "v5"} {
		must(c.DeletePolicyVersion(ctx, &iam.DeletePolicyVersionInput{PolicyArn: p.Arn, VersionId: aws.String(id)}))(t)
	}
	must(c.DeletePolicy(ctx, &iam.DeletePolicyInput{PolicyArn: p.Arn}))(t)
	must(c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: aws.String("app")}))(t)
	_, err = c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: p.Arn})
	wantCode(t, err, "NoSuchEntity")
}
