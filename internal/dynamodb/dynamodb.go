// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dynamodb emulates Amazon DynamoDB in memory: tables with hash and
// range keys, global and local secondary indexes, the expression language
// (key conditions, filters, conditions, updates, projections), batches,
// transactions, TTL expiry and tags.
package dynamodb

import (
	"encoding/json"
	"hash/fnv"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const maxItemSize = 400 * 1024

// Service is the DynamoDB emulator.
type Service struct {
	awsproto.JSONService
	mu     sync.Mutex
	tables map[string]*table // by region + "/" + name
}

// KeySchemaElement is one key of a table or index.
type KeySchemaElement struct {
	AttributeName string `json:"AttributeName"`
	KeyType       string `json:"KeyType"`
}

// AttributeDefinition declares a key attribute's type.
type AttributeDefinition struct {
	AttributeName string `json:"AttributeName"`
	AttributeType string `json:"AttributeType"`
}

// Projection is an index's projection.
type Projection struct {
	ProjectionType   string   `json:"ProjectionType,omitempty"`
	NonKeyAttributes []string `json:"NonKeyAttributes,omitempty"`
}

// Throughput is provisioned capacity.
type Throughput struct {
	ReadCapacityUnits  int64 `json:"ReadCapacityUnits"`
	WriteCapacityUnits int64 `json:"WriteCapacityUnits"`
}

// Tag is a resource tag.
type Tag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type indexDef struct {
	IndexName             string
	KeySchema             []KeySchemaElement
	Projection            Projection
	ProvisionedThroughput *Throughput
}

type index struct {
	def               indexDef
	hashKey, rangeKey string
	global            bool
}

type table struct {
	name, arn, id, region string
	created               time.Time
	keySchema             []KeySchemaElement
	attrDefs              []AttributeDefinition
	hashKey, rangeKey     string
	indexes               []*index
	items                 map[string]Item
	billingMode           string
	throughput            Throughput
	streamSpec            map[string]any
	streamLabel           string
	ttlAttribute          string
	tags                  []Tag
	deletionProtection    bool
	sseSpec               map[string]any
	tableClass            string
}

// New returns a DynamoDB emulator.
func New() *Service {
	s := &Service{tables: map[string]*table{}}
	s.JSONService = awsproto.JSONService{
		ErrorPrefix: "com.amazonaws.dynamodb.v20120810#",
		Ops: map[string]awsproto.JSONOp{
			"CreateTable":               s.createTable,
			"DeleteTable":               s.deleteTable,
			"DescribeTable":             s.describeTable,
			"ListTables":                s.listTables,
			"UpdateTable":               s.updateTable,
			"PutItem":                   s.putItem,
			"GetItem":                   s.getItem,
			"DeleteItem":                s.deleteItem,
			"UpdateItem":                s.updateItem,
			"Query":                     s.query,
			"Scan":                      s.scan,
			"BatchWriteItem":            s.batchWriteItem,
			"BatchGetItem":              s.batchGetItem,
			"TransactWriteItems":        s.transactWriteItems,
			"TransactGetItems":          s.transactGetItems,
			"DescribeTimeToLive":        s.describeTimeToLive,
			"UpdateTimeToLive":          s.updateTimeToLive,
			"TagResource":               s.tagResource,
			"UntagResource":             s.untagResource,
			"ListTagsOfResource":        s.listTagsOfResource,
			"DescribeContinuousBackups": s.describeContinuousBackups,
			"DescribeLimits":            s.describeLimits,
			"DescribeEndpoints":         s.describeEndpoints,
		},
	}
	return s
}

func validation(format string, args ...any) error { return awsproto.Validation(format, args...) }

func notFound() error {
	return awsproto.Errorf(http.StatusBadRequest, "ResourceNotFoundException", "Requested resource not found")
}

func conditionFailed(old Item, returnOld bool) error {
	e := awsproto.Errorf(http.StatusBadRequest, "ConditionalCheckFailedException", "The conditional request failed")
	if returnOld && old != nil {
		e.Fields = map[string]any{"Item": old}
	}
	return e
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// table finds a table by name or ARN. It is called with s.mu held.
func (s *Service) table(r *http.Request, name string) (*table, error) {
	if strings.HasPrefix(name, "arn:") {
		for _, t := range s.tables {
			if t.arn == name {
				return t, nil
			}
		}
		return nil, notFound()
	}
	t, ok := s.tables[awsproto.Region(r)+"/"+name]
	if !ok {
		return nil, notFound()
	}
	return t, nil
}

func keysOf(schema []KeySchemaElement) (hash, rng string) {
	for _, k := range schema {
		switch k.KeyType {
		case "HASH":
			hash = k.AttributeName
		case "RANGE":
			rng = k.AttributeName
		}
	}
	return hash, rng
}

func (t *table) attrType(name string) string {
	for _, d := range t.attrDefs {
		if d.AttributeName == name {
			return d.AttributeType
		}
	}
	return ""
}

// primaryKey validates an item's (or key's) primary key and encodes it.
func (t *table) primaryKey(it Item, exact bool) (string, error) {
	if exact {
		n := 1
		if t.rangeKey != "" {
			n = 2
		}
		if len(it) != n {
			return "", validation("The provided key element does not match the schema")
		}
	}
	h := it[t.hashKey]
	if h == nil {
		return "", validation("One or more parameter values were invalid: Missing the key %s in the item", t.hashKey)
	}
	if h.Type() != t.attrType(t.hashKey) {
		return "", validation(
			"One or more parameter values were invalid: Type mismatch for key %s expected: %s actual: %s",
			t.hashKey,
			t.attrType(t.hashKey),
			h.Type(),
		)
	}
	if (h.S != nil && *h.S == "") || (h.B != nil && len(h.B) == 0) {
		return "", validation(
			"One or more parameter values are not valid. The AttributeValue for a key attribute cannot contain an empty string value. Key: %s",
			t.hashKey,
		)
	}
	key := keyString(h)
	if t.rangeKey != "" {
		rv := it[t.rangeKey]
		if rv == nil {
			return "", validation("One or more parameter values were invalid: Missing the key %s in the item", t.rangeKey)
		}
		if rv.Type() != t.attrType(t.rangeKey) {
			return "", validation(
				"One or more parameter values were invalid: Type mismatch for key %s expected: %s actual: %s",
				t.rangeKey,
				t.attrType(t.rangeKey),
				rv.Type(),
			)
		}
		if (rv.S != nil && *rv.S == "") || (rv.B != nil && len(rv.B) == 0) {
			return "", validation(
				"One or more parameter values are not valid. The AttributeValue for a key attribute cannot contain an empty string value. Key: %s",
				t.rangeKey,
			)
		}
		key += "\x00" + keyString(rv)
	}
	return key, nil
}

func (t *table) validateItem(it Item) error {
	if it.size() > maxItemSize {
		return validation("Item size has exceeded the maximum allowed size")
	}
	for _, idx := range t.indexes {
		for _, k := range []string{idx.hashKey, idx.rangeKey} {
			if v := it[k]; k != "" && v != nil && v.Type() != t.attrType(k) {
				return validation(
					"One or more parameter values were invalid: Type mismatch for Index Key %s Expected: %s Actual: %s IndexName: %s",
					k,
					t.attrType(k),
					v.Type(),
					idx.def.IndexName,
				)
			}
		}
	}
	for _, v := range it {
		if (v.SS != nil && len(v.SS) == 0) || (v.NS != nil && len(v.NS) == 0) || (v.BS != nil && len(v.BS) == 0) {
			return validation("One or more parameter values were invalid: An number set  may not be empty")
		}
	}
	return nil
}

// keyItem returns just the table key attributes of an item.
func (t *table) keyItem(it Item) Item {
	out := Item{t.hashKey: it[t.hashKey]}
	if t.rangeKey != "" {
		out[t.rangeKey] = it[t.rangeKey]
	}
	return out
}

// live reports whether an item has not passed its TTL.
func (t *table) live(it Item, now time.Time) bool {
	if t.ttlAttribute == "" {
		return true
	}
	v := it[t.ttlAttribute]
	if v == nil || v.N == nil {
		return true
	}
	exp, err := strconv.ParseFloat(*v.N, 64)
	return err != nil || exp <= 0 || float64(now.Unix()) < exp
}

// get returns the live item at a key, or nil.
func (t *table) get(pk string) Item {
	it, ok := t.items[pk]
	if !ok || !t.live(it, time.Now()) {
		return nil
	}
	return it
}

// ---- tables ----

type tableInput struct {
	TableName                   string
	KeySchema                   []KeySchemaElement
	AttributeDefinitions        []AttributeDefinition
	GlobalSecondaryIndexes      []indexDef
	LocalSecondaryIndexes       []indexDef
	BillingMode                 string
	ProvisionedThroughput       *Throughput
	StreamSpecification         map[string]any
	SSESpecification            map[string]any
	Tags                        []Tag
	DeletionProtectionEnabled   *bool
	TableClass                  string
	GlobalSecondaryIndexUpdates []struct {
		Create *indexDef
		Delete *struct{ IndexName string }
		Update *indexDef
	}
}

func (s *Service) createTable(r *http.Request, body []byte) (any, error) {
	var in tableInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.TableName) < 3 || len(in.TableName) > 255 {
		return nil, validation("TableName must be at least 3 characters long and at most 255 characters long")
	}
	hash, rng := keysOf(in.KeySchema)
	if hash == "" {
		return nil, validation("Invalid KeySchema: Some index key attribute have no definition")
	}
	region := awsproto.Region(r)
	t := &table{
		name:        in.TableName,
		region:      region,
		created:     time.Now(),
		keySchema:   in.KeySchema,
		attrDefs:    in.AttributeDefinitions,
		hashKey:     hash,
		rangeKey:    rng,
		items:       map[string]Item{},
		billingMode: in.BillingMode,
		streamSpec:  in.StreamSpecification,
		tags:        in.Tags,
		sseSpec:     in.SSESpecification,
		tableClass:  in.TableClass,
		arn:         awsproto.ARN("dynamodb", region, "table/"+in.TableName),
		id:          awsproto.NewID(),
	}
	if in.DeletionProtectionEnabled != nil {
		t.deletionProtection = *in.DeletionProtectionEnabled
	}
	if t.billingMode == "" {
		t.billingMode = "PROVISIONED"
	}
	if in.ProvisionedThroughput != nil {
		t.throughput = *in.ProvisionedThroughput
	}
	if enabled, _ := in.StreamSpecification["StreamEnabled"].(bool); enabled {
		t.streamLabel = time.Now().UTC().Format("2006-01-02T15:04:05.000")
	}
	for _, k := range []string{hash, rng} {
		if k != "" && t.attrType(k) == "" {
			return nil, validation(
				"One or more parameter values were invalid: Some index key attributes are not defined in AttributeDefinitions. Keys: [%s]",
				k,
			)
		}
	}
	for _, d := range in.GlobalSecondaryIndexes {
		idx, err := t.newIndex(d, true)
		if err != nil {
			return nil, err
		}
		t.indexes = append(t.indexes, idx)
	}
	for _, d := range in.LocalSecondaryIndexes {
		idx, err := t.newIndex(d, false)
		if err != nil {
			return nil, err
		}
		t.indexes = append(t.indexes, idx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tables[region+"/"+in.TableName]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "ResourceInUseException", "Table already exists: %s", in.TableName)
	}
	s.tables[region+"/"+in.TableName] = t
	return map[string]any{"TableDescription": t.describe()}, nil
}

func (t *table) newIndex(d indexDef, global bool) (*index, error) {
	h, rk := keysOf(d.KeySchema)
	if h == "" || t.attrType(h) == "" || (rk != "" && t.attrType(rk) == "") {
		return nil, validation(
			"One or more parameter values were invalid: Some index key attributes are not defined in AttributeDefinitions. IndexName: %s",
			d.IndexName,
		)
	}
	if !global && h != t.hashKey {
		return nil, validation(
			"One or more parameter values were invalid: Index KeySchema does not have the same leading hash key as table KeySchema for index: %s",
			d.IndexName,
		)
	}
	for _, other := range t.indexes {
		if other.def.IndexName == d.IndexName {
			return nil, validation("One or more parameter values were invalid: Duplicate index name: %s", d.IndexName)
		}
	}
	if d.Projection.ProjectionType == "" {
		d.Projection.ProjectionType = "ALL"
	}
	return &index{def: d, hashKey: h, rangeKey: rk, global: global}, nil
}

func (t *table) describe() map[string]any {
	size := 0
	for _, it := range t.items {
		size += it.size()
	}
	d := map[string]any{
		"TableName":            t.name,
		"TableArn":             t.arn,
		"TableId":              t.id,
		"TableStatus":          "ACTIVE",
		"KeySchema":            t.keySchema,
		"AttributeDefinitions": t.attrDefs,
		"CreationDateTime":     epoch(t.created),
		"ItemCount":            len(t.items),
		"TableSizeBytes":       size,
		"ProvisionedThroughput": map[string]any{
			"ReadCapacityUnits":      t.throughput.ReadCapacityUnits,
			"WriteCapacityUnits":     t.throughput.WriteCapacityUnits,
			"NumberOfDecreasesToday": 0,
		},
		"BillingModeSummary": map[string]any{
			"BillingMode":                       t.billingMode,
			"LastUpdateToPayPerRequestDateTime": epoch(t.created),
		},
		"DeletionProtectionEnabled": t.deletionProtection,
	}
	if t.tableClass != "" {
		d["TableClassSummary"] = map[string]any{"TableClass": t.tableClass}
	}
	if t.streamSpec != nil {
		d["StreamSpecification"] = t.streamSpec
		if t.streamLabel != "" {
			d["LatestStreamLabel"] = t.streamLabel
			d["LatestStreamArn"] = t.arn + "/stream/" + t.streamLabel
		}
	}
	if t.sseSpec != nil {
		if enabled, _ := t.sseSpec["Enabled"].(bool); enabled {
			d["SSEDescription"] = map[string]any{
				"Status":          "ENABLED",
				"SSEType":         "KMS",
				"KMSMasterKeyArn": awsproto.ARN("kms", t.region, "key/"+awsproto.NewID()),
			}
		}
	}
	var gsis, lsis []map[string]any
	for _, idx := range t.indexes {
		count, isize := 0, 0
		for _, it := range t.items {
			if idx.has(it) {
				count++
				isize += it.size()
			}
		}
		m := map[string]any{
			"IndexName": idx.def.IndexName, "KeySchema": idx.def.KeySchema, "Projection": idx.def.Projection,
			"IndexSizeBytes": isize, "ItemCount": count, "IndexArn": t.arn + "/index/" + idx.def.IndexName,
		}
		if idx.global {
			m["IndexStatus"] = "ACTIVE"
			tp := Throughput{}
			if idx.def.ProvisionedThroughput != nil {
				tp = *idx.def.ProvisionedThroughput
			}
			m["ProvisionedThroughput"] = map[string]any{
				"ReadCapacityUnits":      tp.ReadCapacityUnits,
				"WriteCapacityUnits":     tp.WriteCapacityUnits,
				"NumberOfDecreasesToday": 0,
			}
			gsis = append(gsis, m)
		} else {
			lsis = append(lsis, m)
		}
	}
	if gsis != nil {
		d["GlobalSecondaryIndexes"] = gsis
	}
	if lsis != nil {
		d["LocalSecondaryIndexes"] = lsis
	}
	return d
}

func (idx *index) has(it Item) bool {
	return it[idx.hashKey] != nil && (idx.rangeKey == "" || it[idx.rangeKey] != nil)
}

func (s *Service) deleteTable(r *http.Request, body []byte) (any, error) {
	var in struct{ TableName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	if t.deletionProtection {
		return nil, validation(
			"Resource cannot be deleted as it is currently protected against deletion. Disable deletion protection first.",
		)
	}
	delete(s.tables, t.region+"/"+t.name)
	d := t.describe()
	d["TableStatus"] = "DELETING"
	return map[string]any{"TableDescription": d}, nil
}

func (s *Service) describeTable(r *http.Request, body []byte) (any, error) {
	var in struct{ TableName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	return map[string]any{"Table": t.describe()}, nil
}

func (s *Service) listTables(r *http.Request, body []byte) (any, error) {
	var in struct {
		ExclusiveStartTableName string
		Limit                   int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	names := []string{}
	for _, t := range s.tables {
		if t.region == region && t.name > in.ExclusiveStartTableName {
			names = append(names, t.name)
		}
	}
	s.mu.Unlock()
	sort.Strings(names)
	out := map[string]any{}
	if in.Limit > 0 && len(names) > in.Limit {
		names = names[:in.Limit]
		out["LastEvaluatedTableName"] = names[len(names)-1]
	}
	out["TableNames"] = names
	return out, nil
}

func (s *Service) updateTable(r *http.Request, body []byte) (any, error) {
	var in tableInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	for _, d := range in.AttributeDefinitions {
		if t.attrType(d.AttributeName) == "" {
			t.attrDefs = append(t.attrDefs, d)
		}
	}
	if in.BillingMode != "" {
		t.billingMode = in.BillingMode
	}
	if in.ProvisionedThroughput != nil {
		t.throughput = *in.ProvisionedThroughput
	}
	if in.StreamSpecification != nil {
		t.streamSpec = in.StreamSpecification
		if enabled, _ := in.StreamSpecification["StreamEnabled"].(bool); enabled {
			t.streamLabel = time.Now().UTC().Format("2006-01-02T15:04:05.000")
		}
	}
	if in.DeletionProtectionEnabled != nil {
		t.deletionProtection = *in.DeletionProtectionEnabled
	}
	if in.TableClass != "" {
		t.tableClass = in.TableClass
	}
	if in.SSESpecification != nil {
		t.sseSpec = in.SSESpecification
	}
	for _, u := range in.GlobalSecondaryIndexUpdates {
		switch {
		case u.Create != nil:
			idx, err := t.newIndex(*u.Create, true)
			if err != nil {
				return nil, err
			}
			t.indexes = append(t.indexes, idx)
		case u.Delete != nil:
			kept := t.indexes[:0]
			found := false
			for _, idx := range t.indexes {
				if idx.def.IndexName == u.Delete.IndexName && idx.global {
					found = true
					continue
				}
				kept = append(kept, idx)
			}
			if !found {
				return nil, notFound()
			}
			t.indexes = kept
		case u.Update != nil:
			for _, idx := range t.indexes {
				if idx.def.IndexName == u.Update.IndexName {
					idx.def.ProvisionedThroughput = u.Update.ProvisionedThroughput
				}
			}
		}
	}
	return map[string]any{"TableDescription": t.describe()}, nil
}

// ---- single-item writes ----

type writeInput struct {
	TableName                           string
	Item                                Item
	Key                                 Item
	ConditionExpression                 string
	UpdateExpression                    string
	ExpressionAttributeNames            map[string]string
	ExpressionAttributeValues           map[string]*AV
	ReturnValues                        string
	ReturnValuesOnConditionCheckFailure string
}

func checkCondition(in *writeInput, cur Item) error {
	c, err := parseConditionExpr(in.ConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues)
	if err != nil {
		return validation("%v", err)
	}
	if c != nil && !c.eval(cur) {
		return conditionFailed(cur, in.ReturnValuesOnConditionCheckFailure == "ALL_OLD")
	}
	return nil
}

// planPut returns the key and new item a PutItem would write.
func planPut(t *table, in *writeInput, lookup func(string) Item) (string, Item, Item, error) {
	pk, err := t.primaryKey(in.Item, false)
	if err != nil {
		return "", nil, nil, err
	}
	if err := t.validateItem(in.Item); err != nil {
		return "", nil, nil, err
	}
	cur := lookup(pk)
	if err := checkCondition(in, cur); err != nil {
		return "", nil, nil, err
	}
	return pk, in.Item, cur, nil
}

func planDelete(t *table, in *writeInput, lookup func(string) Item) (string, Item, error) {
	pk, err := t.primaryKey(in.Key, true)
	if err != nil {
		return "", nil, err
	}
	cur := lookup(pk)
	if err := checkCondition(in, cur); err != nil {
		return "", nil, err
	}
	return pk, cur, nil
}

func planUpdate(t *table, in *writeInput, lookup func(string) Item) (string, Item, Item, error) {
	pk, err := t.primaryKey(in.Key, true)
	if err != nil {
		return "", nil, nil, err
	}
	cur := lookup(pk)
	if err := checkCondition(in, cur); err != nil {
		return "", nil, nil, err
	}
	next := cur.clone()
	if next == nil {
		next = in.Key.clone()
	}
	if in.UpdateExpression != "" {
		u, err := parseUpdateExpr(in.UpdateExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues)
		if err != nil {
			return "", nil, nil, validation("%v", err)
		}
		for _, list := range [][]path{pathsOfSets(u), u.removes, pathsOfAdds(u.adds), pathsOfAdds(u.deletes)} {
			for _, pa := range list {
				if pa[0].name == t.hashKey || pa[0].name == t.rangeKey {
					return "", nil, nil, validation(
						"One or more parameter values were invalid: Cannot update attribute %s. This attribute is part of the key",
						pa[0].name,
					)
				}
			}
		}
		if err := u.apply(next); err != nil {
			return "", nil, nil, validation("%v", err)
		}
	}
	if err := t.validateItem(next); err != nil {
		return "", nil, nil, err
	}
	return pk, next, cur, nil
}

func pathsOfSets(u *updateExpr) []path {
	var out []path
	for _, s := range u.sets {
		out = append(out, s.p)
	}
	return out
}

func pathsOfAdds(a []addAction) []path {
	var out []path
	for _, x := range a {
		out = append(out, x.p)
	}
	return out
}

func (s *Service) putItem(r *http.Request, body []byte) (any, error) {
	var in writeInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	pk, item, old, err := planPut(t, &in, t.get)
	if err != nil {
		return nil, err
	}
	t.items[pk] = item
	if in.ReturnValues == "ALL_OLD" && old != nil {
		return map[string]any{"Attributes": old}, nil
	}
	return struct{}{}, nil
}

func (s *Service) deleteItem(r *http.Request, body []byte) (any, error) {
	var in writeInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	pk, old, err := planDelete(t, &in, t.get)
	if err != nil {
		return nil, err
	}
	delete(t.items, pk)
	if in.ReturnValues == "ALL_OLD" && old != nil {
		return map[string]any{"Attributes": old}, nil
	}
	return struct{}{}, nil
}

func (s *Service) updateItem(r *http.Request, body []byte) (any, error) {
	var in writeInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	pk, next, old, err := planUpdate(t, &in, t.get)
	if err != nil {
		return nil, err
	}
	t.items[pk] = next
	var attrs Item
	switch in.ReturnValues {
	case "ALL_NEW":
		attrs = next
	case "ALL_OLD":
		attrs = old
	case "UPDATED_NEW":
		attrs = changed(old, next, next)
	case "UPDATED_OLD":
		attrs = changed(old, next, old)
	}
	if attrs != nil {
		return map[string]any{"Attributes": attrs}, nil
	}
	return struct{}{}, nil
}

// changed returns, from src, the top-level attributes that differ between a and b.
func changed(a, b, src Item) Item {
	out := Item{}
	for k := range src {
		if !equal(a[k], b[k]) {
			out[k] = src[k]
		}
	}
	return out
}

// ---- reads ----

func (s *Service) getItem(r *http.Request, body []byte) (any, error) {
	var in struct {
		TableName                string
		Key                      Item
		ProjectionExpression     string
		ExpressionAttributeNames map[string]string
		AttributesToGet          []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	proj, err := projectionOf(in.ProjectionExpression, in.ExpressionAttributeNames, in.AttributesToGet)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	pk, err := t.primaryKey(in.Key, true)
	if err != nil {
		return nil, err
	}
	it := t.get(pk)
	if it == nil {
		return struct{}{}, nil
	}
	return map[string]any{"Item": project(it, proj)}, nil
}

func projectionOf(expr string, names map[string]string, attrs []string) ([]path, error) {
	if len(attrs) > 0 {
		out := make([]path, len(attrs))
		for i, a := range attrs {
			out[i] = path{{name: a}}
		}
		return out, nil
	}
	p, err := parseProjection(expr, names)
	if err != nil {
		return nil, validation("Invalid ProjectionExpression: %v", err)
	}
	return p, nil
}

type readInput struct {
	TableName                 string
	IndexName                 string
	KeyConditionExpression    string
	FilterExpression          string
	ProjectionExpression      string
	ExpressionAttributeNames  map[string]string
	ExpressionAttributeValues map[string]*AV
	ScanIndexForward          *bool
	Limit                     int
	ExclusiveStartKey         Item
	Select                    string
	Segment                   int
	TotalSegments             int
}

func (s *Service) query(r *http.Request, body []byte) (any, error) {
	var in readInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.KeyConditionExpression == "" {
		return nil, validation(
			"Either the KeyConditions or KeyConditionExpression parameter must be specified in the request.",
		)
	}
	return s.read(r, &in, true)
}

func (s *Service) scan(r *http.Request, body []byte) (any, error) {
	var in readInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	return s.read(r, &in, false)
}

func (s *Service) read(r *http.Request, in *readInput, isQuery bool) (any, error) {
	keyCond, err := parseConditionExpr(
		in.KeyConditionExpression,
		in.ExpressionAttributeNames,
		in.ExpressionAttributeValues,
	)
	if err != nil {
		return nil, validation("Invalid KeyConditionExpression: %v", err)
	}
	filter, err := parseConditionExpr(in.FilterExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues)
	if err != nil {
		return nil, validation("Invalid FilterExpression: %v", err)
	}
	proj, err := projectionOf(in.ProjectionExpression, in.ExpressionAttributeNames, nil)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	var idx *index
	if in.IndexName != "" {
		for _, x := range t.indexes {
			if x.def.IndexName == in.IndexName {
				idx = x
			}
		}
		if idx == nil {
			return nil, validation("The table does not have the specified index: %s", in.IndexName)
		}
	}

	now := time.Now()
	var items []Item
	for _, it := range t.items {
		if !t.live(it, now) || (idx != nil && !idx.has(it)) {
			continue
		}
		if keyCond != nil && !keyCond.eval(it) {
			continue
		}
		if in.TotalSegments > 1 {
			h := fnv.New32a()
			_, _ = h.Write([]byte(keyString(it[t.hashKey])))
			if int(h.Sum32()%uint32(in.TotalSegments)) != in.Segment {
				continue
			}
		}
		items = append(items, it)
	}
	less := t.orderFunc(idx, isQuery)
	sort.Slice(items, func(i, j int) bool { return less(items[i], items[j]) < 0 })
	forward := in.ScanIndexForward == nil || *in.ScanIndexForward
	if !forward {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}
	if in.ExclusiveStartKey != nil {
		start := 0
		for start < len(items) {
			c := less(items[start], in.ExclusiveStartKey)
			if (forward && c > 0) || (!forward && c < 0) {
				break
			}
			start++
		}
		items = items[start:]
	}

	out := []Item{}
	scanned := 0
	var lastKey Item
	for i, it := range items {
		if in.Limit > 0 && scanned >= in.Limit {
			break
		}
		scanned++
		if in.Limit > 0 && scanned == in.Limit && i < len(items)-1 {
			lastKey = t.keyItem(it)
			if idx != nil {
				lastKey[idx.hashKey] = it[idx.hashKey]
				if idx.rangeKey != "" {
					lastKey[idx.rangeKey] = it[idx.rangeKey]
				}
			}
		}
		if filter != nil && !filter.eval(it) {
			continue
		}
		view := it
		if idx != nil {
			view = idx.projectItem(t, it)
		}
		out = append(out, project(view, proj))
	}
	res := map[string]any{"Count": len(out), "ScannedCount": scanned}
	if in.Select != "COUNT" {
		res["Items"] = out
	}
	if lastKey != nil {
		res["LastEvaluatedKey"] = lastKey
	}
	return res, nil
}

// orderFunc orders items as a query (by the range key) or scan (by primary key) returns them.
func (t *table) orderFunc(idx *index, isQuery bool) func(a, b Item) int {
	cmpAttr := func(a, b Item, name string) int {
		if name == "" {
			return 0
		}
		c, ok := compare(a[name], b[name])
		if !ok {
			return strings.Compare(keyString(orNull(a[name])), keyString(orNull(b[name])))
		}
		return c
	}
	return func(a, b Item) int {
		if idx != nil {
			if !isQuery {
				if c := strings.Compare(keyString(orNull(a[idx.hashKey])), keyString(orNull(b[idx.hashKey]))); c != 0 {
					return c
				}
			}
			if c := cmpAttr(a, b, idx.rangeKey); c != 0 {
				return c
			}
		}
		if c := strings.Compare(keyString(orNull(a[t.hashKey])), keyString(orNull(b[t.hashKey]))); c != 0 {
			return c
		}
		return cmpAttr(a, b, t.rangeKey)
	}
}

func orNull(v *AV) *AV {
	if v == nil {
		return &AV{}
	}
	return v
}

func (idx *index) projectItem(t *table, it Item) Item {
	switch idx.def.Projection.ProjectionType {
	case "KEYS_ONLY", "INCLUDE":
		out := t.keyItem(it)
		out[idx.hashKey] = it[idx.hashKey]
		if idx.rangeKey != "" {
			out[idx.rangeKey] = it[idx.rangeKey]
		}
		for _, a := range idx.def.Projection.NonKeyAttributes {
			if v, ok := it[a]; ok {
				out[a] = v
			}
		}
		return out
	}
	return it
}

// ---- batches ----

func (s *Service) batchWriteItem(r *http.Request, body []byte) (any, error) {
	var in struct {
		RequestItems map[string][]struct {
			PutRequest    *struct{ Item Item }
			DeleteRequest *struct{ Key Item }
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	n := 0
	for _, reqs := range in.RequestItems {
		n += len(reqs)
	}
	if n == 0 || n > 25 {
		return nil, validation("Too many items requested for the BatchWriteItem call")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type op struct {
		t    *table
		pk   string
		item Item
	}
	var ops []op
	for name, reqs := range in.RequestItems {
		t, err := s.table(r, name)
		if err != nil {
			return nil, err
		}
		for _, req := range reqs {
			switch {
			case req.PutRequest != nil:
				pk, err := t.primaryKey(req.PutRequest.Item, false)
				if err != nil {
					return nil, err
				}
				if err := t.validateItem(req.PutRequest.Item); err != nil {
					return nil, err
				}
				ops = append(ops, op{t, pk, req.PutRequest.Item})
			case req.DeleteRequest != nil:
				pk, err := t.primaryKey(req.DeleteRequest.Key, true)
				if err != nil {
					return nil, err
				}
				ops = append(ops, op{t, pk, nil})
			}
		}
	}
	for _, o := range ops {
		if o.item == nil {
			delete(o.t.items, o.pk)
		} else {
			o.t.items[o.pk] = o.item
		}
	}
	return map[string]any{"UnprocessedItems": map[string]any{}}, nil
}

func (s *Service) batchGetItem(r *http.Request, body []byte) (any, error) {
	var in struct {
		RequestItems map[string]struct {
			Keys                     []Item
			ProjectionExpression     string
			ExpressionAttributeNames map[string]string
			AttributesToGet          []string
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	responses := map[string][]Item{}
	for name, req := range in.RequestItems {
		t, err := s.table(r, name)
		if err != nil {
			return nil, err
		}
		proj, err := projectionOf(req.ProjectionExpression, req.ExpressionAttributeNames, req.AttributesToGet)
		if err != nil {
			return nil, err
		}
		responses[name] = []Item{}
		for _, k := range req.Keys {
			pk, err := t.primaryKey(k, true)
			if err != nil {
				return nil, err
			}
			if it := t.get(pk); it != nil {
				responses[name] = append(responses[name], project(it, proj))
			}
		}
	}
	return map[string]any{"Responses": responses, "UnprocessedKeys": map[string]any{}}, nil
}

// ---- transactions ----

func (s *Service) transactWriteItems(r *http.Request, body []byte) (any, error) {
	var in struct {
		TransactItems []struct {
			ConditionCheck *writeInput
			Put            *writeInput
			Delete         *writeInput
			Update         *writeInput
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if len(in.TransactItems) == 0 || len(in.TransactItems) > 100 {
		return nil, validation("Member must have length less than or equal to 100")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type staged struct {
		t    *table
		pk   string
		item Item
	}
	overlay := map[*table]map[string]Item{}
	lookupFor := func(t *table) func(string) Item {
		return func(pk string) Item {
			if m, ok := overlay[t]; ok {
				if it, ok := m[pk]; ok {
					return it
				}
			}
			return t.get(pk)
		}
	}
	var writes []staged
	reasons := make([]map[string]any, len(in.TransactItems))
	failed := false
	seen := map[string]bool{}
	for i, ti := range in.TransactItems {
		reasons[i] = map[string]any{"Code": "None"}
		var w *writeInput
		switch {
		case ti.ConditionCheck != nil:
			w = ti.ConditionCheck
		case ti.Put != nil:
			w = ti.Put
		case ti.Delete != nil:
			w = ti.Delete
		case ti.Update != nil:
			w = ti.Update
		default:
			return nil, validation("TransactItems can only contain one of Check, Put, Update or Delete")
		}
		t, err := s.table(r, w.TableName)
		if err != nil {
			return nil, err
		}
		lookup := lookupFor(t)
		var pk string
		var next Item
		switch {
		case ti.ConditionCheck != nil:
			pk, _, err = planDelete(t, w, lookup)
			if err == nil {
				next = lookup(pk)
			}
		case ti.Put != nil:
			pk, next, _, err = planPut(t, w, lookup)
		case ti.Delete != nil:
			pk, _, err = planDelete(t, w, lookup)
		case ti.Update != nil:
			pk, next, _, err = planUpdate(t, w, lookup)
		}
		if err != nil {
			if e, ok := err.(*awsproto.Error); ok && e.Code == "ConditionalCheckFailedException" {
				reasons[i] = map[string]any{"Code": "ConditionalCheckFailed", "Message": "The conditional request failed"}
				if item, ok := e.Fields["Item"]; ok {
					reasons[i]["Item"] = item
				}
				failed = true
				continue
			}
			return nil, err
		}
		id := t.arn + "|" + pk
		if seen[id] {
			return nil, validation("Transaction request cannot include multiple operations on one item")
		}
		seen[id] = true
		if ti.ConditionCheck == nil {
			if overlay[t] == nil {
				overlay[t] = map[string]Item{}
			}
			overlay[t][pk] = next
			writes = append(writes, staged{t, pk, next})
		}
	}
	if failed {
		codes := make([]string, len(reasons))
		for i, rs := range reasons {
			codes[i] = rs["Code"].(string)
		}
		e := awsproto.Errorf(
			http.StatusBadRequest,
			"TransactionCanceledException",
			"Transaction canceled, please refer cancellation reasons for specific reasons [%s]",
			strings.Join(codes, ", "),
		)
		e.Fields = map[string]any{"CancellationReasons": reasons}
		return nil, e
	}
	for _, w := range writes {
		if w.item == nil {
			delete(w.t.items, w.pk)
		} else {
			w.t.items[w.pk] = w.item
		}
	}
	return struct{}{}, nil
}

func (s *Service) transactGetItems(r *http.Request, body []byte) (any, error) {
	var in struct {
		TransactItems []struct {
			Get struct {
				TableName                string
				Key                      Item
				ProjectionExpression     string
				ExpressionAttributeNames map[string]string
			}
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	responses := []map[string]any{}
	for _, ti := range in.TransactItems {
		t, err := s.table(r, ti.Get.TableName)
		if err != nil {
			return nil, err
		}
		proj, err := projectionOf(ti.Get.ProjectionExpression, ti.Get.ExpressionAttributeNames, nil)
		if err != nil {
			return nil, err
		}
		pk, err := t.primaryKey(ti.Get.Key, true)
		if err != nil {
			return nil, err
		}
		if it := t.get(pk); it != nil {
			responses = append(responses, map[string]any{"Item": project(it, proj)})
		} else {
			responses = append(responses, map[string]any{})
		}
	}
	return map[string]any{"Responses": responses}, nil
}

// ---- TTL, tags, and what Terraform reads ----

func (s *Service) describeTimeToLive(r *http.Request, body []byte) (any, error) {
	var in struct{ TableName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	desc := map[string]any{"TimeToLiveStatus": "DISABLED"}
	if t.ttlAttribute != "" {
		desc = map[string]any{"TimeToLiveStatus": "ENABLED", "AttributeName": t.ttlAttribute}
	}
	return map[string]any{"TimeToLiveDescription": desc}, nil
}

func (s *Service) updateTimeToLive(r *http.Request, body []byte) (any, error) {
	var in struct {
		TableName               string
		TimeToLiveSpecification struct {
			AttributeName string
			Enabled       bool
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.TableName)
	if err != nil {
		return nil, err
	}
	if in.TimeToLiveSpecification.Enabled {
		t.ttlAttribute = in.TimeToLiveSpecification.AttributeName
	} else {
		t.ttlAttribute = ""
	}
	return map[string]any{"TimeToLiveSpecification": in.TimeToLiveSpecification}, nil
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceArn string
		Tags        []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	for _, tag := range in.Tags {
		replaced := false
		for i := range t.tags {
			if t.tags[i].Key == tag.Key {
				t.tags[i].Value, replaced = tag.Value, true
			}
		}
		if !replaced {
			t.tags = append(t.tags, tag)
		}
	}
	return nil, nil
}

func (s *Service) untagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceArn string
		TagKeys     []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	kept := t.tags[:0]
	for _, tag := range t.tags {
		if !containsStr(in.TagKeys, tag.Key) {
			kept = append(kept, tag)
		}
	}
	t.tags = kept
	return nil, nil
}

func (s *Service) listTagsOfResource(r *http.Request, body []byte) (any, error) {
	var in struct{ ResourceArn string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.table(r, in.ResourceArn)
	if err != nil {
		return nil, err
	}
	tags := t.tags
	if tags == nil {
		tags = []Tag{}
	}
	return map[string]any{"Tags": tags}, nil
}

func (s *Service) describeContinuousBackups(r *http.Request, body []byte) (any, error) {
	var in struct{ TableName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.table(r, in.TableName); err != nil {
		return nil, err
	}
	return json.RawMessage(
		`{"ContinuousBackupsDescription":{"ContinuousBackupsStatus":"ENABLED","PointInTimeRecoveryDescription":{"PointInTimeRecoveryStatus":"DISABLED"}}}`,
	), nil
}

func (s *Service) describeLimits(*http.Request, []byte) (any, error) {
	return map[string]int{
		"AccountMaxReadCapacityUnits":  80000,
		"AccountMaxWriteCapacityUnits": 80000,
		"TableMaxReadCapacityUnits":    40000,
		"TableMaxWriteCapacityUnits":   40000,
	}, nil
}

func (s *Service) describeEndpoints(r *http.Request, _ []byte) (any, error) {
	return map[string]any{"Endpoints": []map[string]any{{"Address": r.Host, "CachePeriodInMinutes": 1440}}}, nil
}
