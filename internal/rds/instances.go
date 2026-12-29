// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rds

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// instance is a DB instance.
type instance struct {
	created            time.Time
	endpoint           engines.Endpoint
	engineStatus       engines.Status
	id                 string
	arn                string
	region             string
	host               string
	engine             string
	version            string
	class              string
	username           string
	password           string
	dbName             string
	resourceID         string
	storageType        string
	subnetGroup        string
	paramGroup         string
	zone               string
	securityGroups     []string
	tags               []Tag
	storage            int
	port               int32
	deleting           bool
	deletionProtection bool
	publiclyAccessible bool
	storageEncrypted   bool
}

func (in *instance) ref() engines.Ref {
	return engines.Ref{Service: Name, Region: in.region, ID: in.id}
}

func (in *instance) spec() engines.Spec {
	return engines.Spec{
		Ref:        in.ref(),
		Kind:       supported[in.engine].kind,
		Version:    in.version,
		Username:   in.username,
		Password:   in.password,
		Database:   in.dbName,
		Hosts:      []string{in.host},
		Port:       in.port,
		Nodes:      1,
		StorageGiB: in.storage,
	}
}

// status is the instance's DBInstanceStatus: the engine's state, in RDS's
// words.
func (in *instance) status() string {
	if in.deleting {
		return statusDeleting
	}
	switch in.engineStatus.State {
	case engines.Available:
		return statusAvailable
	case engines.Restarting:
		return "rebooting"
	case engines.Modifying:
		return "modifying"
	case engines.Deleting:
		return statusDeleting
	case engines.Failed, engines.Gone:
		return "failed"
	}
	return statusCreating
}

// refresh reads the engine's state. It reports false for an instance being
// deleted whose engine is gone: the instance is gone too.
func (s *Service) refresh(r *http.Request, in *instance) bool {
	ep, st, err := s.engines.Status(r.Context(), in.ref())
	if err != nil {
		// A driver that cannot say keeps the last state it reported.
		return true
	}
	if st.State == engines.Gone && in.deleting {
		return false
	}
	in.engineStatus = st
	if len(ep.Addresses) > 0 {
		in.endpoint = ep
	}
	return true
}

// live are the region's instances, those whose deletion finished dropped.
func (s *Service) live(r *http.Request, reg *region) map[string]*instance {
	for id, in := range reg.instances {
		if in.deleting && !s.refresh(r, in) {
			delete(reg.instances, id)
		}
	}
	return reg.instances
}

// ---- the wire's DBInstance ----

type dbInstance struct {
	Endpoint                         *endpoint `xml:"Endpoint,omitempty"`
	DBSubnetGroup                    *dbSubnetGroup
	InstanceCreateTime               time.Time
	DBInstanceIdentifier             string
	DBInstanceArn                    string
	DBInstanceClass                  string
	DBInstanceStatus                 string
	Engine                           string
	EngineVersion                    string
	MasterUsername                   string
	DBName                           string `xml:",omitempty"`
	DbiResourceID                    string `xml:"DbiResourceId"`
	AvailabilityZone                 string
	StorageType                      string
	DBParameterGroups                []parameterGroupStatus       `xml:"DBParameterGroups>DBParameterGroup"`
	VpcSecurityGroups                []vpcSecurityGroupMembership `xml:"VpcSecurityGroups>VpcSecurityGroupMembership"`
	TagList                          []Tag                        `xml:"TagList>Tag"`
	AllocatedStorage                 int
	BackupRetentionPeriod            int
	IAMDatabaseAuthenticationEnabled bool
	MultiAZ                          bool
	PubliclyAccessible               bool
	StorageEncrypted                 bool
	DeletionProtection               bool
	AutoMinorVersionUpgrade          bool
}

type endpoint struct {
	Address string
	Port    int32
}

type parameterGroupStatus struct {
	DBParameterGroupName string
	ParameterApplyStatus string
}

type vpcSecurityGroupMembership struct {
	VpcSecurityGroupID string `xml:"VpcSecurityGroupId"`
	Status             string
}

func (s *Service) wire(reg *region, in *instance) dbInstance {
	out := dbInstance{
		InstanceCreateTime:   in.created,
		DBInstanceIdentifier: in.id,
		DBInstanceArn:        in.arn,
		DBInstanceClass:      in.class,
		DBInstanceStatus:     in.status(),
		Engine:               in.engine,
		EngineVersion:        in.version,
		MasterUsername:       in.username,
		DBName:               in.dbName,
		DbiResourceID:        in.resourceID,
		AvailabilityZone:     in.zone,
		StorageType:          in.storageType,
		AllocatedStorage:     in.storage,
		DBParameterGroups: []parameterGroupStatus{
			{DBParameterGroupName: in.paramGroup, ParameterApplyStatus: "in-sync"},
		},
		VpcSecurityGroups:       []vpcSecurityGroupMembership{},
		TagList:                 in.tags,
		BackupRetentionPeriod:   1,
		PubliclyAccessible:      in.publiclyAccessible,
		StorageEncrypted:        in.storageEncrypted,
		DeletionProtection:      in.deletionProtection,
		AutoMinorVersionUpgrade: true,
	}
	for _, g := range in.securityGroups {
		out.VpcSecurityGroups = append(out.VpcSecurityGroups,
			vpcSecurityGroupMembership{VpcSecurityGroupID: g, Status: "active"})
	}
	if g, ok := reg.subnetGroups[in.subnetGroup]; ok {
		w := g.wire()
		out.DBSubnetGroup = &w
	}
	// RDS reports no endpoint until the instance first serves.
	if st := out.DBInstanceStatus; st != statusCreating && st != "failed" {
		a := in.endpoint.At(0)
		host, port := a.Host, a.Port
		if host == "" {
			host = in.host
		}
		if port == 0 {
			port = in.port
		}
		out.Endpoint = &endpoint{Address: host, Port: port}
	}
	return out
}

type instanceResult struct {
	DBInstance dbInstance
}

// ---- operations ----

func (s *Service) createDBInstance(r *http.Request) (any, error) {
	reg := s.region(r)
	regionName := awsproto.Region(r)
	id := r.Form.Get("DBInstanceIdentifier")
	if err := checkIdentifier("DBInstanceIdentifier", id, 63); err != nil {
		return nil, err
	}
	id = strings.ToLower(id)
	if _, ok := s.live(r, reg)[id]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "DBInstanceAlreadyExists", "DB instance already exists")
	}
	if err := refuseOutOfScope(r); err != nil {
		return nil, err
	}
	in := &instance{
		id: id, region: regionName, created: time.Now().UTC().Truncate(time.Millisecond),
		arn:        awsproto.ARN(Name, regionName, "db:"+id),
		host:       endpointHost(regionName, id),
		resourceID: "db-" + awsproto.RandomString(26, idAlphabet),
		zone:       regionName + "a",
	}
	if err := s.configure(r, reg, in); err != nil {
		return nil, err
	}
	ep, st, err := s.engines.Ensure(r.Context(), in.spec())
	if err != nil {
		return nil, engineError(err)
	}
	in.endpoint, in.engineStatus = ep, st
	reg.instances[id] = in
	return instanceResult{DBInstance: s.wire(reg, in)}, nil
}

// refuseOutOfScope refuses the options that ask for what localaws's RDS
// does not do.
func refuseOutOfScope(r *http.Request) error {
	if r.Form.Get("DBClusterIdentifier") != "" {
		return invalidCombination("localaws's RDS does not run Aurora DB clusters.")
	}
	for _, opt := range []string{"MultiAZ", "EnableIAMDatabaseAuthentication", "ManageMasterUserPassword"} {
		on, _, err := boolParam(r, opt)
		if err != nil {
			return err
		}
		if on {
			return invalidCombination("localaws's RDS does not support %s.", opt)
		}
	}
	return nil
}

// configure validates CreateDBInstance's parameters into in.
func (s *Service) configure(r *http.Request, reg *region, in *instance) error {
	info, err := configureEngine(r, in)
	if err != nil {
		return err
	}
	if err := configureStorage(r, info, in); err != nil {
		return err
	}
	return s.configurePlacement(r, reg, in)
}

// configureEngine is the engine, its version, the class and the master
// user.
func configureEngine(r *http.Request, in *instance) (engineInfo, error) {
	info, err := configureVersion(r, in)
	if err != nil {
		return info, err
	}
	in.username = r.Form.Get("MasterUsername")
	if in.username == "" {
		return info, invalidValue("The parameter MasterUsername must be provided and must not be blank.")
	}
	if len(in.username) > info.maxUser || !userPattern.MatchString(in.username) || in.username == "rdsadmin" {
		return info, invalidValue("The parameter MasterUsername is not a valid user name: it must begin with a "+
			"letter, contain only letters, digits and underscores, and be at most %d characters.", info.maxUser)
	}
	in.password = r.Form.Get("MasterUserPassword")
	if in.password == "" {
		return info, invalidValue("The parameter MasterUserPassword must be provided and must not be blank.")
	}
	if err := checkPassword(info, in.password); err != nil {
		return info, err
	}
	in.dbName = r.Form.Get("DBName")
	if in.dbName != "" && (len(in.dbName) > info.maxDBName || !dbNamePattern.MatchString(in.dbName)) {
		return info, invalidValue("The parameter DBName is not valid: it must begin with a letter and contain "+
			"only letters, digits and underscores, at most %d characters.", info.maxDBName)
	}
	return info, nil
}

func configureVersion(r *http.Request, in *instance) (engineInfo, error) {
	in.engine = r.Form.Get("Engine")
	if in.engine == "" {
		return engineInfo{}, invalidValue("The parameter Engine must be provided and must not be blank.")
	}
	info, ok := supported[in.engine]
	if !ok {
		return info, invalidValue("Invalid DB engine: %s. localaws's RDS runs postgres and mysql.", in.engine)
	}
	version, ok := resolveVersion(in.engine, r.Form.Get("EngineVersion"))
	if !ok {
		return info, invalidCombination("Cannot find version %s for %s", r.Form.Get("EngineVersion"), in.engine)
	}
	in.version = version
	in.class = r.Form.Get("DBInstanceClass")
	if in.class == "" {
		return info, invalidValue("The parameter DBInstanceClass must be provided and must not be blank.")
	}
	if !strings.HasPrefix(in.class, "db.") {
		return info, invalidValue("Invalid DB Instance class: %s", in.class)
	}
	return info, nil
}

// configureStorage is the storage and the port.
func configureStorage(r *http.Request, info engineInfo, in *instance) error {
	var err error
	if in.storage, err = intParam(r, "AllocatedStorage", defaultStorage); err != nil {
		return err
	}
	if in.storage < defaultStorage || in.storage > maxStorage {
		return invalidCombination("Invalid storage size for engine name %s and storage type gp2: %d",
			in.engine, in.storage)
	}
	in.storageType = r.Form.Get("StorageType")
	if in.storageType == "" {
		in.storageType = "gp2"
	}
	port, err := intParam(r, "Port", int(info.port))
	if err != nil {
		return err
	}
	if port < minPort || port > 65535 {
		return invalidValue("Invalid port %d: the port must be from %d to 65535.", port, minPort)
	}
	in.port = int32(port) //nolint:gosec // checked above
	return nil
}

// configurePlacement is the zone, the groups, the tags and the flags.
func (s *Service) configurePlacement(r *http.Request, reg *region, in *instance) error {
	if z := r.Form.Get("AvailabilityZone"); z != "" {
		if !strings.HasPrefix(z, in.region) {
			return invalidValue("Invalid availability zone %s for region %s.", z, in.region)
		}
		in.zone = z
	}
	if in.subnetGroup = strings.ToLower(r.Form.Get("DBSubnetGroupName")); in.subnetGroup != "" {
		if _, ok := reg.subnetGroups[in.subnetGroup]; !ok {
			return subnetGroupNotFound(in.subnetGroup)
		}
	}
	in.paramGroup = strings.ToLower(r.Form.Get("DBParameterGroupName"))
	if in.paramGroup == "" {
		in.paramGroup = "default." + family(in.engine, in.version)
	} else if err := s.checkParamGroupFor(reg, in.paramGroup, in.engine, in.version); err != nil {
		return err
	}
	in.securityGroups = list(r, "VpcSecurityGroupIds", "VpcSecurityGroupId")
	var err error
	if in.tags, err = parseTags(r); err != nil {
		return err
	}
	for _, opt := range []struct {
		dst  *bool
		name string
	}{
		{&in.deletionProtection, "DeletionProtection"},
		{&in.publiclyAccessible, "PubliclyAccessible"},
		{&in.storageEncrypted, "StorageEncrypted"},
	} {
		if *opt.dst, _, err = boolParam(r, opt.name); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) describeDBInstances(r *http.Request) (any, error) {
	reg := s.region(r)
	want := r.Form.Get("DBInstanceIdentifier")
	if strings.HasPrefix(want, "arn:") {
		want = want[strings.LastIndexByte(want, ':')+1:]
	}
	want = strings.ToLower(want)
	filters := map[string][]string{}
	for _, f := range awsproto.IndexedParams(r.Form, "Filters.Filter") {
		var vals []string
		for k, v := range f {
			if strings.HasPrefix(k, "Values.Value.") {
				vals = append(vals, v)
			}
		}
		filters[f["Name"]] = vals
	}
	ids := make([]string, 0, len(reg.instances))
	for id := range reg.instances {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := []dbInstance{}
	for _, id := range ids {
		in := reg.instances[id]
		if want != "" && id != want {
			continue
		}
		if !s.refresh(r, in) {
			delete(reg.instances, id)
			continue
		}
		if !matches(filters, in) {
			continue
		}
		out = append(out, s.wire(reg, in))
	}
	if want != "" && len(out) == 0 {
		return nil, instanceNotFound(want)
	}
	return struct {
		DBInstances []dbInstance `xml:"DBInstances>DBInstance"`
	}{out}, nil
}

// matches applies DescribeDBInstances' filters.
func matches(filters map[string][]string, in *instance) bool {
	for name, vals := range filters {
		var have string
		switch name {
		case "db-instance-id":
			if slices.Contains(vals, in.arn) {
				continue
			}
			have = in.id
		case "engine":
			have = in.engine
		default:
			continue
		}
		if !slices.Contains(vals, have) {
			return false
		}
	}
	return true
}

// find is the instance a request names, its engine state refreshed.
func (s *Service) find(r *http.Request) (*region, *instance, error) {
	reg := s.region(r)
	id := strings.ToLower(r.Form.Get("DBInstanceIdentifier"))
	if id == "" {
		return nil, nil, invalidValue("The parameter DBInstanceIdentifier must be provided and must not be blank.")
	}
	in, ok := reg.instances[id]
	if !ok {
		return nil, nil, instanceNotFound(id)
	}
	if !s.refresh(r, in) {
		delete(reg.instances, id)
		return nil, nil, instanceNotFound(id)
	}
	return reg, in, nil
}

func (s *Service) deleteDBInstance(r *http.Request) (any, error) {
	reg, in, err := s.find(r)
	if err != nil {
		return nil, err
	}
	skip, _, err := boolParam(r, "SkipFinalSnapshot")
	if err != nil {
		return nil, err
	}
	switch {
	case in.deleting:
		return nil, invalidState("Instance %s is already being deleted.", in.id)
	case in.deletionProtection:
		return nil, invalidCombination(
			"Cannot delete protected DB Instance, please disable deletion protection and try again.",
		)
	case !skip && r.Form.Get("FinalDBSnapshotIdentifier") == "":
		return nil, invalidCombination("FinalDBSnapshotIdentifier is required unless SkipFinalSnapshot is specified.")
	case !skip:
		return nil, invalidCombination("localaws's RDS takes no snapshots: delete with SkipFinalSnapshot.")
	}
	if err := s.engines.Delete(r.Context(), in.ref()); err != nil {
		return nil, engineError(err)
	}
	in.deleting = true
	return instanceResult{DBInstance: s.wire(reg, in)}, nil
}

func (s *Service) rebootDBInstance(r *http.Request) (any, error) {
	reg, in, err := s.find(r)
	if err != nil {
		return nil, err
	}
	if force, _, err := boolParam(r, "ForceFailover"); err != nil {
		return nil, err
	} else if force {
		return nil, invalidCombination("ForceFailover is for Multi-AZ instances, which localaws's RDS does not run.")
	}
	if st := in.status(); st != statusAvailable {
		return nil, invalidState("Instance %s is not in available state (it is %s).", in.id, st)
	}
	if err := s.engines.Restart(r.Context(), in.ref()); err != nil {
		return nil, engineError(err)
	}
	in.engineStatus = engines.Status{State: engines.Restarting}
	return instanceResult{DBInstance: s.wire(reg, in)}, nil
}

// unmodifiable are the ModifyDBInstance parameters localaws refuses to
// change: the rest it applies (the master password) or stores.
var unmodifiable = []string{
	"NewDBInstanceIdentifier", "EngineVersion", "DBPortNumber", "DBClusterIdentifier",
}

func (s *Service) modifyDBInstance(r *http.Request) (any, error) {
	reg, in, err := s.find(r)
	if err != nil {
		return nil, err
	}
	for _, p := range unmodifiable {
		if v := r.Form.Get(p); v != "" && (p != "EngineVersion" || v != in.version) {
			return nil, invalidCombination("localaws's RDS does not change %s.", p)
		}
	}
	if err := refuseOutOfScope(r); err != nil {
		return nil, err
	}
	if st := in.status(); st != statusAvailable {
		return nil, invalidState("Instance %s is not in available state (it is %s).", in.id, st)
	}
	changed := *in
	if err := s.modified(r, reg, &changed); err != nil {
		return nil, err
	}
	if changed.password != in.password {
		ep, st, err := s.engines.Ensure(r.Context(), changed.spec())
		if err != nil {
			return nil, engineError(err)
		}
		changed.endpoint, changed.engineStatus = ep, st
	}
	*in = changed
	return instanceResult{DBInstance: s.wire(reg, in)}, nil
}

// modified applies ModifyDBInstance's parameters to a copy of the instance.
func (s *Service) modified(r *http.Request, reg *region, in *instance) error {
	for _, opt := range []struct {
		dst  *bool
		name string
	}{
		{&in.deletionProtection, "DeletionProtection"},
		{&in.publiclyAccessible, "PubliclyAccessible"},
	} {
		v, ok, err := boolParam(r, opt.name)
		if err != nil {
			return err
		}
		if ok {
			*opt.dst = v
		}
	}
	if c := r.Form.Get("DBInstanceClass"); c != "" {
		if !strings.HasPrefix(c, "db.") {
			return invalidValue("Invalid DB Instance class: %s", c)
		}
		in.class = c
	}
	n, err := intParam(r, "AllocatedStorage", in.storage)
	if err != nil {
		return err
	}
	if n < in.storage || n > maxStorage {
		return invalidValue("Invalid storage size: %d (it may only grow, to at most %d).", n, maxStorage)
	}
	in.storage = n
	if g := strings.ToLower(r.Form.Get("DBParameterGroupName")); g != "" {
		if err := s.checkParamGroupFor(reg, g, in.engine, in.version); err != nil {
			return err
		}
		in.paramGroup = g
	}
	if g := strings.ToLower(r.Form.Get("DBSubnetGroupName")); g != "" && g != in.subnetGroup {
		return invalidCombination("localaws's RDS does not move an instance to another DB subnet group.")
	}
	if groups := list(r, "VpcSecurityGroupIds", "VpcSecurityGroupId"); len(groups) > 0 {
		in.securityGroups = groups
	}
	if pw := r.Form.Get("MasterUserPassword"); pw != "" {
		if err := checkPassword(supported[in.engine], pw); err != nil {
			return err
		}
		in.password = pw
	}
	return nil
}
