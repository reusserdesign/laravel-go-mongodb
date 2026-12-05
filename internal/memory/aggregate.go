package memory

import (
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// lookupFunc returns the documents of a collection in the same database,
// for $lookup.
type lookupFunc func(collection string) []bson.D

func aggregate(lookup lookupFunc, docs []bson.D, pipeline bson.A) ([]bson.D, error) {
	for _, stage := range pipeline {
		s, ok := stage.(bson.D)
		if !ok || len(s) != 1 {
			return nil, fmt.Errorf("mongodb: each pipeline stage is a document with one stage, but got %v", stage)
		}
		var err error
		if docs, err = runStage(lookup, docs, s[0].Key, s[0].Value); err != nil {
			return nil, err
		}
	}

	return docs, nil
}

func runStage(lookup lookupFunc, docs []bson.D, name string, arg any) ([]bson.D, error) {
	switch name {
	case "$match":
		filter, ok := arg.(bson.D)
		if !ok {
			return nil, fmt.Errorf("mongodb: $match takes a document")
		}
		out := []bson.D{}
		for _, doc := range docs {
			ok, err := matches(doc, filter)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, doc)
			}
		}
		return out, nil
	case "$sort":
		spec, ok := arg.(bson.D)
		if !ok {
			return nil, fmt.Errorf("mongodb: $sort takes a document")
		}
		out := slices.Clone(docs)
		sortDocs(out, spec)
		return out, nil
	case "$skip":
		n, _ := integer(arg)
		if n >= int64(len(docs)) {
			return []bson.D{}, nil
		}
		return docs[n:], nil
	case "$limit", "$sample":
		n, _ := integer(arg)
		if name == "$sample" {
			d, _ := arg.(bson.D)
			size, _ := get(d, "size")
			n, _ = integer(size)
		}
		if n < int64(len(docs)) {
			return docs[:n], nil
		}
		return docs, nil
	case "$count":
		field, _ := arg.(string)
		if len(docs) == 0 {
			return []bson.D{}, nil
		}
		return []bson.D{{{Key: field, Value: int32(len(docs))}}}, nil
	case "$project":
		spec, ok := arg.(bson.D)
		if !ok {
			return nil, fmt.Errorf("mongodb: $project takes a document")
		}
		out := make([]bson.D, len(docs))
		for i, doc := range docs {
			var err error
			if out[i], err = project(doc, spec); err != nil {
				return nil, err
			}
		}
		return out, nil
	case "$set", "$addFields":
		spec, ok := arg.(bson.D)
		if !ok {
			return nil, fmt.Errorf("mongodb: %s takes a document", name)
		}
		out := make([]bson.D, len(docs))
		for i, doc := range docs {
			next := cloneDoc(doc)
			for _, e := range spec {
				v, err := eval(e.Value, doc)
				if err != nil {
					return nil, err
				}
				if v == missing {
					unsetPath(&next, e.Key)
					continue
				}
				if err := setPath(&next, e.Key, v); err != nil {
					return nil, err
				}
			}
			out[i] = next
		}
		return out, nil
	case "$unset":
		fields := bson.A{arg}
		if list, ok := arg.(bson.A); ok {
			fields = list
		}
		out := make([]bson.D, len(docs))
		for i, doc := range docs {
			next := cloneDoc(doc)
			for _, f := range fields {
				if s, ok := f.(string); ok {
					unsetPath(&next, s)
				}
			}
			out[i] = next
		}
		return out, nil
	case "$replaceRoot", "$replaceWith":
		expr := arg
		if name == "$replaceRoot" {
			d, _ := arg.(bson.D)
			expr, _ = get(d, "newRoot")
		}
		out := make([]bson.D, len(docs))
		for i, doc := range docs {
			v, err := eval(expr, doc)
			if err != nil {
				return nil, err
			}
			root, ok := v.(bson.D)
			if !ok {
				return nil, fmt.Errorf("mongodb: %s needs a document", name)
			}
			out[i] = root
		}
		return out, nil
	case "$unwind":
		path, preserve := "", false
		switch u := arg.(type) {
		case string:
			path = u
		case bson.D:
			p, _ := get(u, "path")
			path, _ = p.(string)
			keep, _ := get(u, "preserveNullAndEmptyArrays")
			preserve = truthy(keep)
		}
		field := strings.TrimPrefix(path, "$")
		out := []bson.D{}
		for _, doc := range docs {
			v, ok := resolve(doc, field)
			list, isArray := v.(bson.A)
			switch {
			case !ok || v == nil || isArray && len(list) == 0:
				if preserve {
					out = append(out, doc)
				}
			case !isArray:
				out = append(out, doc)
			default:
				for _, item := range list {
					next := cloneDoc(doc)
					if err := setPath(&next, field, item); err != nil {
						return nil, err
					}
					out = append(out, next)
				}
			}
		}
		return out, nil
	case "$group":
		return group(docs, arg)
	case "$lookup":
		spec, ok := arg.(bson.D)
		if !ok || lookup == nil {
			return nil, unsupported("this $lookup")
		}
		from, _ := get(spec, "from")
		local, _ := get(spec, "localField")
		foreign, _ := get(spec, "foreignField")
		as, _ := get(spec, "as")
		fromName, _ := from.(string)
		localField, _ := local.(string)
		foreignField, _ := foreign.(string)
		asField, _ := as.(string)
		if localField == "" || foreignField == "" {
			return nil, unsupported("$lookup with a pipeline")
		}
		others := lookup(fromName)
		out := make([]bson.D, len(docs))
		for i, doc := range docs {
			values, found := candidates(doc, strings.Split(localField, "."))
			if !found {
				values = []any{nil}
			}
			joined := bson.A{}
			for _, other := range others {
				for _, v := range values {
					if ok, _ := matchField(other, foreignField, v); ok {
						joined = append(joined, other)
						break
					}
				}
			}
			next := cloneDoc(doc)
			if err := setPath(&next, asField, joined); err != nil {
				return nil, err
			}
			out[i] = next
		}
		return out, nil
	case "$search", "$searchMeta", "$vectorSearch", "$rankFusion", "$listSearchIndexes", "$collStats", "$geoNear", "$text":
		return nil, unsupported("the %s stage, which needs MongoDB Atlas or a server", name)
	}

	return nil, unsupported("the %s stage", name)
}

func group(docs []bson.D, arg any) ([]bson.D, error) {
	spec, ok := arg.(bson.D)
	if !ok {
		return nil, fmt.Errorf("mongodb: $group takes a document")
	}
	idExpr, ok := get(spec, "_id")
	if !ok {
		return nil, fmt.Errorf("mongodb: $group needs an _id")
	}
	type bucket struct {
		id   any
		accs []*accumulator
	}
	var buckets []*bucket
	fields := bson.D{}
	for _, e := range spec {
		if e.Key != "_id" {
			fields = append(fields, e)
		}
	}
	for _, doc := range docs {
		id, err := eval(idExpr, doc)
		if err != nil {
			return nil, err
		}
		id = present(id)
		var b *bucket
		for _, existing := range buckets {
			if equal(existing.id, id) {
				b = existing
				break
			}
		}
		if b == nil {
			b = &bucket{id: id}
			for _, f := range fields {
				d, ok := f.Value.(bson.D)
				if !ok || len(d) != 1 {
					return nil, fmt.Errorf("mongodb: the $group field %s needs one accumulator", f.Key)
				}
				b.accs = append(b.accs, newAccumulator(strings.TrimPrefix(d[0].Key, "$")))
			}
			buckets = append(buckets, b)
		}
		for i, f := range fields {
			d := f.Value.(bson.D)
			v, err := eval(d[0].Value, doc)
			if err != nil {
				return nil, err
			}
			if d[0].Key == "$count" {
				v = int32(1)
			}
			b.accs[i].add(v)
		}
	}
	out := make([]bson.D, 0, len(buckets))
	for _, b := range buckets {
		doc := bson.D{{Key: "_id", Value: b.id}}
		for i, f := range fields {
			doc = append(doc, bson.E{Key: f.Key, Value: b.accs[i].result()})
		}
		out = append(out, doc)
	}

	return out, nil
}

// sortDocs sorts docs in place by spec, keeping the order of equal ones.
func sortDocs(docs []bson.D, spec bson.D) {
	slices.SortStableFunc(docs, func(a, b bson.D) int { return compareDocs(a, b, spec) })
}

// compareDocs orders a and b by the sort specification spec.
func compareDocs(a, b bson.D, spec bson.D) int {
	for _, key := range spec {
		if strings.HasPrefix(key.Key, "$") {
			continue
		}
		if _, ok := key.Value.(bson.D); ok {
			continue
		}
		dir, _ := number(key.Value)
		av, _ := sortValue(a, key.Key, dir < 0)
		bv, _ := sortValue(b, key.Key, dir < 0)
		if c := compare(av, bv); c != 0 {
			if dir < 0 {
				return -c
			}
			return c
		}
	}

	return 0
}

// sortValue returns the value a sort compares: an array's least element
// ascending and its greatest descending.
func sortValue(doc bson.D, path string, desc bool) (any, bool) {
	v, ok := resolve(doc, path)
	list, isArray := v.(bson.A)
	if !isArray || len(list) == 0 {
		return v, ok
	}
	best := list[0]
	for _, item := range list[1:] {
		if c := compare(item, best); desc && c > 0 || !desc && c < 0 {
			best = item
		}
	}

	return best, true
}

// project applies a $project or find projection to doc.
func project(doc bson.D, spec bson.D) (bson.D, error) {
	include, exclude := false, false
	for _, e := range spec {
		if e.Key == "_id" {
			continue
		}
		switch v := e.Value.(type) {
		case bool, int32, int64, float64:
			if truthy(v) {
				include = true
			} else {
				exclude = true
			}
		default:
			include = true
		}
	}
	if include && exclude {
		return nil, fmt.Errorf("mongodb: a projection can't both include and exclude fields")
	}
	idSpec, idSet := get(spec, "_id")
	if !include {
		out := cloneDoc(doc)
		for _, e := range spec {
			if !truthy(e.Value) {
				unsetPath(&out, e.Key)
			}
		}
		return out, nil
	}
	out := bson.D{}
	if !idSet || truthy(idSpec) {
		if id, ok := get(doc, "_id"); ok {
			out = append(out, bson.E{Key: "_id", Value: id})
		}
	}
	for _, e := range spec {
		if e.Key == "_id" {
			if idSet && !isFlag(idSpec) {
				v, err := eval(idSpec, doc)
				if err != nil {
					return nil, err
				}
				set(&out, "_id", present(v))
			}
			continue
		}
		if isFlag(e.Value) {
			if !truthy(e.Value) {
				continue
			}
			if v, ok := resolve(doc, e.Key); ok {
				if err := setPath(&out, e.Key, clone(v)); err != nil {
					return nil, err
				}
			}
			continue
		}
		v, err := eval(e.Value, doc)
		if err != nil {
			return nil, err
		}
		if v == missing {
			continue
		}
		if err := setPath(&out, e.Key, v); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func isFlag(v any) bool {
	switch v.(type) {
	case bool, int32, int64, float64:
		return true
	}

	return false
}
