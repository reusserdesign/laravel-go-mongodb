package memory

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// apply returns doc after update, an operator document or a pipeline.
// filter resolves the positional $ operator, and inserting reports whether
// the update creates the document of an upsert, which $setOnInsert needs.
func apply(doc bson.D, update any, filter bson.D, inserting bool) (bson.D, error) {
	switch u := update.(type) {
	case bson.A:
		return pipelineUpdate(doc, u)
	case bson.D:
		if len(u) > 0 && !strings.HasPrefix(u[0].Key, "$") {
			return nil, fmt.Errorf("mongodb: an update document holds operators such as $set, but got %q", u[0].Key)
		}
		out := cloneDoc(doc)
		for _, op := range u {
			fields, ok := op.Value.(bson.D)
			if !ok {
				return nil, fmt.Errorf("mongodb: %s takes a document", op.Key)
			}
			for _, f := range fields {
				path, err := positional(out, f.Key, filter)
				if err != nil {
					return nil, err
				}
				if err := applyOperator(&out, op.Key, path, f.Value, inserting); err != nil {
					return nil, err
				}
			}
		}
		return out, nil
	}

	return nil, fmt.Errorf("mongodb: an update is a document or a pipeline, but got %T", update)
}

// positional replaces the $ in path with the index of the first array
// element that the filter matched.
func positional(doc bson.D, path string, filter bson.D) (string, error) {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		if part != "$" {
			continue
		}
		prefix := strings.Join(parts[:i], ".")
		array, _ := resolve(doc, prefix)
		list, ok := array.(bson.A)
		if !ok {
			return "", fmt.Errorf("mongodb: the positional operator in %s didn't find an array", path)
		}
		index := -1
		for j, item := range list {
			if elementMatches(item, prefix, filter) {
				index = j
				break
			}
		}
		if index < 0 {
			return "", fmt.Errorf("mongodb: the positional operator in %s didn't find the match it needs from the query", path)
		}
		parts[i] = strconv.Itoa(index)
	}

	return strings.Join(parts, "."), nil
}

func elementMatches(item any, prefix string, filter bson.D) bool {
	matched := false
	for _, e := range filter {
		switch {
		case e.Key == prefix:
			ok, _ := matchField(bson.D{{Key: "v", Value: item}}, "v", e.Value)
			if !ok {
				return false
			}
			matched = true
		case strings.HasPrefix(e.Key, prefix+"."):
			sub, ok := item.(bson.D)
			if !ok {
				return false
			}
			if ok, _ := matchField(sub, strings.TrimPrefix(e.Key, prefix+"."), e.Value); !ok {
				return false
			}
			matched = true
		case e.Key == "$and":
			clauses, _ := e.Value.(bson.A)
			for _, clause := range clauses {
				if d, ok := clause.(bson.D); ok && elementMatches(item, prefix, d) {
					matched = true
				}
			}
		}
	}

	return matched
}

// setPath sets the value at path, creating documents along the way.
func setPath(doc *bson.D, path string, value any) error {
	parts := strings.Split(path, ".")
	var container any = *doc
	updated, err := setIn(container, parts, value)
	if err != nil {
		return err
	}
	*doc = updated.(bson.D)

	return nil
}

func setIn(container any, parts []string, value any) (any, error) {
	switch c := container.(type) {
	case bson.D:
		if len(parts) == 1 {
			set(&c, parts[0], value)
			return c, nil
		}
		inner, ok := get(c, parts[0])
		if !ok || inner == nil {
			inner = bson.D{}
		}
		updated, err := setIn(inner, parts[1:], value)
		if err != nil {
			return nil, err
		}
		set(&c, parts[0], updated)
		return c, nil
	case bson.A:
		i, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("mongodb: can't create field %q in an array", parts[0])
		}
		for len(c) <= i {
			c = append(c, nil)
		}
		if len(parts) == 1 {
			c[i] = value
			return c, nil
		}
		inner := c[i]
		if inner == nil {
			inner = bson.D{}
		}
		updated, err := setIn(inner, parts[1:], value)
		if err != nil {
			return nil, err
		}
		c[i] = updated
		return c, nil
	}

	return nil, fmt.Errorf("mongodb: can't create field %q in a %s", parts[0], typeName(container, true))
}

func unsetPath(doc *bson.D, path string) {
	parts := strings.Split(path, ".")
	if len(parts) == 1 {
		unset(doc, path)
		return
	}
	parent, ok := resolve(*doc, strings.Join(parts[:len(parts)-1], "."))
	if !ok {
		return
	}
	last := parts[len(parts)-1]
	switch p := parent.(type) {
	case bson.D:
		unset(&p, last)
		_ = setPath(doc, strings.Join(parts[:len(parts)-1], "."), p)
	case bson.A:
		if i, err := strconv.Atoi(last); err == nil && i < len(p) {
			p[i] = nil
		}
	}
}

func applyOperator(doc *bson.D, op, path string, arg any, inserting bool) error {
	current, exists := resolve(*doc, path)
	switch op {
	case "$set":
		return setPath(doc, path, clone(arg))
	case "$setOnInsert":
		if inserting {
			return setPath(doc, path, clone(arg))
		}
		return nil
	case "$unset":
		unsetPath(doc, path)
		return nil
	case "$inc", "$mul":
		if !exists || current == nil && op == "$inc" {
			if op == "$mul" {
				zero, _ := combine("$multiply", int32(0), arg)
				return setPath(doc, path, zero)
			}
			return setPath(doc, path, arg)
		}
		if _, ok := number(current); !ok {
			return fmt.Errorf("mongodb: cannot apply %s to a value of non-numeric type %s at %s", op, typeName(current, true), path)
		}
		name := map[string]string{"$inc": "$add", "$mul": "$multiply"}[op]
		result, err := combine(name, current, arg)
		if err != nil {
			return err
		}
		return setPath(doc, path, result)
	case "$min", "$max":
		if !exists || op == "$min" && compare(arg, current) < 0 || op == "$max" && compare(arg, current) > 0 {
			return setPath(doc, path, arg)
		}
		return nil
	case "$currentDate":
		return setPath(doc, path, bson.NewDateTimeFromTime(time.Now()))
	case "$rename":
		to, ok := arg.(string)
		if !ok {
			return fmt.Errorf("mongodb: $rename takes the new name as a string")
		}
		if !exists {
			return nil
		}
		unsetPath(doc, path)
		return setPath(doc, to, current)
	case "$push", "$addToSet":
		var list bson.A
		if exists && current != nil {
			var ok bool
			if list, ok = current.(bson.A); !ok {
				return fmt.Errorf("mongodb: the field %s must be an array but is of type %s", path, typeName(current, true))
			}
		}
		items := bson.A{arg}
		var slice *int64
		if d, ok := arg.(bson.D); ok {
			if each, ok := get(d, "$each"); ok {
				items, _ = each.(bson.A)
				if s, ok := get(d, "$slice"); ok {
					n, _ := integer(s)
					slice = &n
				}
			}
		}
		out := append(bson.A{}, list...)
		for _, item := range items {
			if op == "$addToSet" && containsValue(out, item) {
				continue
			}
			out = append(out, clone(item))
		}
		if slice != nil {
			n := *slice
			switch {
			case n >= 0 && int64(len(out)) > n:
				out = out[:n]
			case n < 0 && int64(len(out)) > -n:
				out = out[int64(len(out))+n:]
			}
		}
		return setPath(doc, path, out)
	case "$pull", "$pullAll":
		list, ok := current.(bson.A)
		if !exists || !ok {
			return nil
		}
		out := bson.A{}
		for _, item := range list {
			remove := false
			if op == "$pullAll" {
				all, _ := arg.(bson.A)
				remove = containsValue(all, item)
			} else {
				var err error
				if remove, err = pulls(item, arg); err != nil {
					return err
				}
			}
			if !remove {
				out = append(out, item)
			}
		}
		return setPath(doc, path, out)
	case "$pop":
		list, ok := current.(bson.A)
		if !exists || !ok || len(list) == 0 {
			return nil
		}
		if n, _ := integer(arg); n < 0 {
			return setPath(doc, path, append(bson.A{}, list[1:]...))
		}
		return setPath(doc, path, append(bson.A{}, list[:len(list)-1]...))
	}

	return unsupported("the update operator %s", op)
}

func containsValue(list bson.A, v any) bool {
	for _, item := range list {
		if equal(item, v) {
			return true
		}
	}

	return false
}

// pulls reports whether $pull's condition removes item.
func pulls(item, condition any) (bool, error) {
	if isOperatorDoc(condition) {
		return matchField(bson.D{{Key: "v", Value: item}}, "v", condition)
	}
	if cond, ok := condition.(bson.D); ok {
		if sub, ok := item.(bson.D); ok {
			return matches(sub, cond)
		}
		return false, nil
	}

	return equal(item, condition), nil
}

func pipelineUpdate(doc bson.D, pipeline bson.A) (bson.D, error) {
	docs := []bson.D{cloneDoc(doc)}
	for _, stage := range pipeline {
		s, ok := stage.(bson.D)
		if !ok || len(s) != 1 {
			return nil, fmt.Errorf("mongodb: each stage of an update pipeline is a document with one stage")
		}
		switch s[0].Key {
		case "$set", "$addFields", "$unset", "$project", "$replaceRoot", "$replaceWith":
		default:
			return nil, fmt.Errorf("mongodb: an update pipeline can't use %s", s[0].Key)
		}
		var err error
		if docs, err = runStage(nil, docs, s[0].Key, s[0].Value); err != nil {
			return nil, err
		}
	}
	if len(docs) != 1 {
		return nil, fmt.Errorf("mongodb: an update pipeline returned %d documents", len(docs))
	}

	return docs[0], nil
}
