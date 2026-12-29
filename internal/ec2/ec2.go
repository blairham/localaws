// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package ec2 emulates the EC2 API's networking: VPCs, subnets, security
// groups and their rules, internet gateways, route tables, network ACLs and
// tags, plus the regions, availability zones and account attributes clients
// such as Terraform read first. Every region has a default VPC, made the
// first time the region is used, as a new AWS account has.
//
// EC2 speaks its own query protocol: parameters as in the query protocol but
// with lists flattened without ".member" (SubnetId.1, Filter.1.Value.1), and
// responses with no Result element, lowerCamel names and <item> lists.
package ec2

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const xmlns = "http://ec2.amazonaws.com/doc/2016-11-15/"

const (
	// cidrAnywhere is every IPv4 address.
	cidrAnywhere = "0.0.0.0/0"
	// valueDefault is what EC2 calls the default security group, tenancy
	// and DHCP options.
	valueDefault = "default"
	// gatewayLocal is the target of a VPC's own route.
	gatewayLocal     = "local"
	stateAssociated  = "associated"
	optInNotRequired = "opt-in-not-required"
	keyCIDRShort     = "cidr"
)

// op handles one EC2 action. It returns the response's fields, marshaled
// inside <ActionResponse>; nil is a bare response.
type op func(r *http.Request, p params) (any, error)

// Service is the EC2 emulator.
type Service struct {
	ops     map[string]op
	regions map[string]*region
	mu      sync.Mutex
}

// New returns an EC2 emulator.
func New() *Service {
	s := &Service{regions: map[string]*region{}}
	s.ops = map[string]op{
		"DescribeRegions":           s.describeRegions,
		"DescribeAvailabilityZones": s.describeAvailabilityZones,
		"DescribeAccountAttributes": s.describeAccountAttributes,

		"CreateVpc":            s.createVpc,
		"DescribeVpcs":         s.describeVpcs,
		"DeleteVpc":            s.deleteVpc,
		"ModifyVpcAttribute":   s.modifyVpcAttribute,
		"DescribeVpcAttribute": s.describeVpcAttribute,

		"CreateSubnet":          s.createSubnet,
		"DescribeSubnets":       s.describeSubnets,
		"DeleteSubnet":          s.deleteSubnet,
		"ModifySubnetAttribute": s.modifySubnetAttribute,

		"CreateSecurityGroup":           s.createSecurityGroup,
		"DescribeSecurityGroups":        s.describeSecurityGroups,
		"DeleteSecurityGroup":           s.deleteSecurityGroup,
		"AuthorizeSecurityGroupIngress": s.authorizeIngress,
		"AuthorizeSecurityGroupEgress":  s.authorizeEgress,
		"RevokeSecurityGroupIngress":    s.revokeIngress,
		"RevokeSecurityGroupEgress":     s.revokeEgress,
		"DescribeSecurityGroupRules":    s.describeSecurityGroupRules,

		"CreateInternetGateway":    s.createInternetGateway,
		"DescribeInternetGateways": s.describeInternetGateways,
		"DeleteInternetGateway":    s.deleteInternetGateway,
		"AttachInternetGateway":    s.attachInternetGateway,
		"DetachInternetGateway":    s.detachInternetGateway,

		"CreateRouteTable":             s.createRouteTable,
		"DescribeRouteTables":          s.describeRouteTables,
		"DeleteRouteTable":             s.deleteRouteTable,
		"CreateRoute":                  s.createRoute,
		"ReplaceRoute":                 s.replaceRoute,
		"DeleteRoute":                  s.deleteRoute,
		"AssociateRouteTable":          s.associateRouteTable,
		"DisassociateRouteTable":       s.disassociateRouteTable,
		"ReplaceRouteTableAssociation": s.replaceRouteTableAssociation,

		"CreateNetworkAcl":             s.createNetworkACL,
		"DescribeNetworkAcls":          s.describeNetworkACLs,
		"DeleteNetworkAcl":             s.deleteNetworkACL,
		"ReplaceNetworkAclAssociation": s.replaceNetworkACLAssociation,
		"CreateNetworkAclEntry":        s.createNetworkACLEntry,
		"DeleteNetworkAclEntry":        s.deleteNetworkACLEntry,

		"CreateTags":   s.createTags,
		"DeleteTags":   s.deleteTags,
		"DescribeTags": s.describeTags,
	}
	return s
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := awsproto.ParseForm(r); err != nil {
		writeError(w, awsproto.Errorf(http.StatusBadRequest, "MalformedQueryString", "%v", err))
		return
	}
	action := r.Form.Get("Action")
	awsproto.SetOperation(r, action)
	h, ok := s.ops[action]
	if !ok {
		writeError(
			w,
			awsproto.Errorf(http.StatusBadRequest, "InvalidAction", "The action %s is not valid for this web service.", action),
		)
		return
	}
	p := params(r.Form)
	if p.bool("DryRun") {
		writeError(
			w,
			awsproto.Errorf(
				http.StatusPreconditionFailed,
				"DryRunOperation",
				"Request would have succeeded, but DryRun flag is set.",
			),
		)
		return
	}
	s.mu.Lock()
	out, err := h(r, p)
	s.mu.Unlock()
	if err != nil {
		writeError(w, err)
		return
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	start := xml.StartElement{
		Name: xml.Name{Local: action + "Response"},
		Attr: []xml.Attr{{Name: xml.Name{Local: "xmlns"}, Value: xmlns}},
	}
	if out == nil {
		out = struct{}{}
	}
	var inner bytes.Buffer
	if err := xml.NewEncoder(&inner).EncodeElement(out, start); err != nil {
		writeError(w, err)
		return
	}
	// The request ID is the response element's first child.
	doc := inner.Bytes()
	cut := bytes.IndexByte(doc, '>') + 1
	if bytes.HasSuffix(doc[:cut], []byte("/>")) {
		doc = append(doc[:cut-2:cut-2], []byte("></"+action+"Response>")...)
		cut--
	}
	buf.Write(doc[:cut])
	fmt.Fprintf(&buf, "<requestId>%s</requestId>", awsproto.NewID())
	buf.Write(doc[cut:])
	w.Header().Set("Content-Type", "text/xml;charset=UTF-8")
	_, _ = w.Write(buf.Bytes()) //nolint:errcheck // the client went away; nothing to do
}

func writeError(w http.ResponseWriter, err error) {
	e := &awsproto.Error{}
	ok := errors.As(err, &e)
	if !ok {
		e = awsproto.Errorf(http.StatusInternalServerError, "InternalError", "%v", err)
	}
	w.Header().Set("Content-Type", "text/xml;charset=UTF-8")
	w.WriteHeader(e.Status)
	// The status is already sent; a write that fails here has no one left to tell.
	_, _ = fmt.Fprintf( //nolint:errcheck,gosec // see above; G705 is a false positive: the message is escaped with EscapeXML and the code is one of ours
		w,
		`%s<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error></Errors><RequestID>%s</RequestID></Response>`,
		xml.Header,
		e.Code,
		awsproto.EscapeXML(e.Message),
		awsproto.NewID(),
	)
}

// done is the response of an action that answers only whether it worked.
type done struct {
	Return bool `xml:"return"`
}

var succeeded = done{Return: true}

func badRequest(code, format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, code, format, args...)
}

func invalidParam(format string, args ...any) error {
	return badRequest("InvalidParameterValue", format, args...)
}

func missing(name string) error {
	return badRequest("MissingParameter", "The request must contain the parameter %s", name)
}

// ---- parameters ----

// params is an action's query parameters.
type params map[string][]string

func (p params) get(k string) string {
	if v := p[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (p params) required(k string) (string, error) {
	v := p.get(k)
	if v == "" {
		return "", missing(k)
	}
	return v, nil
}

func (p params) bool(k string) bool { return strings.EqualFold(p.get(k), "true") }

// optBool is a boolean that may be absent.
func (p params) optBool(k string) *bool {
	v := p.get(k)
	if v == "" {
		return nil
	}
	b := strings.EqualFold(v, "true")
	return &b
}

func (p params) int(k string) (int, bool) {
	n, err := strconv.Atoi(p.get(k))
	return n, err == nil
}

// list is the values of k.1, k.2, ... in index order.
func (p params) list(k string) []string {
	var out []string
	for _, g := range p.groups(k) {
		if v := g.get(""); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// groups is one params per index of k.N.*, keyed by what follows "k.N.";
// the value of k.N itself is under "".
func (p params) groups(k string) []params {
	byIndex := map[int]params{}
	for name, v := range p {
		if !strings.HasPrefix(name, k+".") {
			continue
		}
		rest := name[len(k)+1:]
		idx, field, _ := strings.Cut(rest, ".")
		n, err := strconv.Atoi(idx)
		if err != nil {
			continue
		}
		if byIndex[n] == nil {
			byIndex[n] = params{}
		}
		byIndex[n][field] = v
	}
	keys := make([]int, 0, len(byIndex))
	for n := range byIndex {
		keys = append(keys, n)
	}
	sort.Ints(keys)
	out := make([]params, 0, len(keys))
	for _, n := range keys {
		out = append(out, byIndex[n])
	}
	return out
}

// ---- filters and pagination ----

// filter is one Filter.N: a name and the values any of which may match.
type filter struct {
	name   string
	values []string
}

func filters(p params) []filter {
	groups := p.groups("Filter")
	out := make([]filter, 0, len(groups))
	for _, g := range groups {
		out = append(out, filter{name: g.get("Name"), values: g.list("Value")})
	}
	return out
}

// fields is what a resource can be filtered on: each filter name with the
// resource's values for it. Tags are added by matches.
type fields map[string][]string

// matches says whether a resource passes every filter. A filter name the
// resource type does not know is an error, as in EC2.
func matches(fs []filter, f fields, tags []Tag) (bool, error) {
	for _, flt := range fs {
		have, known := tagValues(flt.name, tags)
		if !known {
			have, known = f[flt.name]
		}
		if !known {
			return false, invalidParam("The filter '%s' is invalid", flt.name)
		}
		if !anyMatch(flt.values, have) {
			return false, nil
		}
	}
	return true, nil
}

// tagValues is the values a tag filter (tag:<key>, tag-key, tag-value)
// sees; false when the name is not a tag filter.
func tagValues(name string, tags []Tag) ([]string, bool) {
	var have []string
	switch {
	case strings.HasPrefix(name, "tag:"):
		key := name[len("tag:"):]
		for _, t := range tags {
			if t.Key == key {
				have = append(have, t.Value)
			}
		}
	case name == "tag-key":
		for _, t := range tags {
			have = append(have, t.Key)
		}
	case name == "tag-value":
		for _, t := range tags {
			have = append(have, t.Value)
		}
	default:
		return nil, false
	}
	return have, true
}

// view is how a describe sees one resource: its response element, its
// filter fields and its tags.
type view[X any] struct {
	item   X
	fields fields
	tags   []Tag
}

// filtered is the response elements of the resources that pass every filter.
func filtered[T, X any](fs []filter, items []T, see func(T) view[X]) ([]X, error) {
	out := make([]X, 0, len(items))
	for _, it := range items {
		v := see(it)
		ok, err := matches(fs, v.fields, v.tags)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, v.item)
		}
	}
	return out, nil
}

// describe is what every paginated Describe* does: the resources named by
// ids (all of them when none is named), those that pass the filters, cut to
// a page.
func describe[T, X any](
	p params, o *ordered[T], ids []string, notFound func(string) error, see func(T) view[X],
) ([]X, string, error) {
	items, err := selected(o, ids, notFound)
	if err != nil {
		return nil, "", err
	}
	return describeAll(p, items, see)
}

// describeAll is the resources that pass the filters, cut to a page.
func describeAll[T, X any](p params, items []T, see func(T) view[X]) ([]X, string, error) {
	out, err := filtered(filters(p), items, see)
	if err != nil {
		return nil, "", err
	}
	return page(out, p)
}

// anyMatch says whether any value matches any pattern; patterns take * and ?.
func anyMatch(patterns, values []string) bool {
	for _, pat := range patterns {
		for _, v := range values {
			if m, err := path.Match(pat, v); err == nil && m || pat == v {
				return true
			}
		}
	}
	return false
}

// page cuts a describe's results to MaxResults from NextToken.
func page[T any](items []T, p params) ([]T, string, error) {
	start := 0
	if t := p.get("NextToken"); t != "" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 0 || n > len(items) {
			return nil, "", invalidParam("The token '%s' is invalid", t)
		}
		start = n
	}
	limit, has := p.int("MaxResults")
	if !has || limit <= 0 {
		return items[start:], "", nil
	}
	end := min(start+limit, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	return items[start:end], next, nil
}

// ---- tags ----

// Tag is an EC2 tag.
type Tag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

// tagSet is how EC2 writes a resource's tags.
type tagSet struct {
	Items []Tag `xml:"item"`
}

// specTags is the tags a create's TagSpecification gives the resource type.
func specTags(p params, resourceType string) []Tag {
	var tags []Tag
	for _, spec := range p.groups("TagSpecification") {
		if spec.get("ResourceType") != resourceType {
			continue
		}
		for _, t := range spec.groups("Tag") {
			tags = setTag(tags, Tag{Key: t.get("Key"), Value: t.get("Value")})
		}
	}
	return tags
}

func setTag(tags []Tag, t Tag) []Tag {
	for i := range tags {
		if tags[i].Key == t.Key {
			tags[i].Value = t.Value
			return tags
		}
	}
	return append(tags, t)
}

// ---- ids ----

func newID(prefix string) string {
	return prefix + "-" + awsproto.RandomString(17, "0123456789abcdef")
}

// ids is the order resources were made in, for stable describes.
type ordered[T any] struct {
	byID  map[string]T
	order []string
}

func newOrdered[T any]() ordered[T] { return ordered[T]{byID: map[string]T{}} }

func (o *ordered[T]) put(id string, v T) {
	if _, ok := o.byID[id]; !ok {
		o.order = append(o.order, id)
	}
	o.byID[id] = v
}

func (o *ordered[T]) remove(id string) {
	delete(o.byID, id)
	o.order = slices.DeleteFunc(o.order, func(x string) bool { return x == id })
}

func (o *ordered[T]) all() []T {
	out := make([]T, 0, len(o.order))
	for _, id := range o.order {
		out = append(out, o.byID[id])
	}
	return out
}

// selected is the resources named by ids (all of them when none is named),
// or a not-found error naming the first that does not exist.
func selected[T any](o *ordered[T], ids []string, notFound func(id string) error) ([]T, error) {
	if len(ids) == 0 {
		return o.all(), nil
	}
	out := make([]T, 0, len(ids))
	for _, id := range ids {
		v, ok := o.byID[id]
		if !ok {
			return nil, notFound(id)
		}
		out = append(out, v)
	}
	return out, nil
}
