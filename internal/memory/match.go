package memory

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/reusserdesign/laravel-go-mongodb/internal/backend"
)

func unsupported(format string, args ...any) error {
	return fmt.Errorf("mongodb: the in-memory backend doesn't run %s; run the test against a server with LARAVEL_GO_MONGODB_TEST_URI: %w", fmt.Sprintf(format, args...), backend.ErrUnsupported)
}

// matches reports whether doc passes the query filter.
func matches(doc bson.D, filter bson.D) (bool, error) {
	for _, e := range filter {
		ok, err := matchElement(doc, e)
		if err != nil || !ok {
			return false, err
		}
	}

	return true, nil
}

func matchElement(doc bson.D, e bson.E) (bool, error) {
	switch e.Key {
	case "$and", "$or", "$nor":
		clauses, ok := e.Value.(bson.A)
		if !ok {
			return false, fmt.Errorf("mongodb: %s takes an array", e.Key)
		}
		for _, clause := range clauses {
			sub, ok := clause.(bson.D)
			if !ok {
				return false, fmt.Errorf("mongodb: each clause of %s is a document", e.Key)
			}
			matched, err := matches(doc, sub)
			if err != nil {
				return false, err
			}
			switch {
			case e.Key == "$and" && !matched:
				return false, nil
			case e.Key == "$or" && matched:
				return true, nil
			case e.Key == "$nor" && matched:
				return false, nil
			}
		}
		return e.Key != "$or" || len(clauses) == 0, nil
	case "$expr":
		v, err := eval(e.Value, doc)
		if err != nil {
			return false, err
		}
		return truthy(v), nil
	case "$comment":
		return true, nil
	}
	if strings.HasPrefix(e.Key, "$") {
		return false, unsupported("the query operator %s", e.Key)
	}

	return matchField(doc, e.Key, e.Value)
}

// isOperatorDoc reports whether v is a document of query operators, such as
// {$gt: 1}, rather than a document to compare with.
func isOperatorDoc(v any) bool {
	d, ok := v.(bson.D)

	return ok && len(d) > 0 && strings.HasPrefix(d[0].Key, "$")
}

func matchField(doc any, path string, condition any) (bool, error) {
	values, found := candidates(doc, strings.Split(path, "."))
	if isOperatorDoc(condition) {
		ops := condition.(bson.D)
		var options string
		if o, ok := get(ops, "$options"); ok {
			options, _ = o.(string)
		}
		for _, op := range ops {
			if op.Key == "$options" {
				continue
			}
			ok, err := matchOperator(op.Key, op.Value, options, values, found)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	}

	return eq(values, found, condition)
}

func eq(values []any, found bool, want any) (bool, error) {
	if re, ok := want.(bson.Regex); ok {
		return regexMatch(values, re.Pattern, re.Options)
	}
	if want == nil {
		if !found {
			return true, nil
		}
	}
	for _, v := range values {
		if equal(v, want) {
			return true, nil
		}
	}

	return false, nil
}

func matchOperator(op string, arg any, options string, values []any, found bool) (bool, error) {
	switch op {
	case "$eq":
		return eq(values, found, arg)
	case "$ne":
		ok, err := eq(values, found, arg)
		return !ok, err
	case "$gt", "$gte", "$lt", "$lte":
		if arg == nil && (op == "$gte" || op == "$lte") && !found {
			return true, nil
		}
		for _, v := range values {
			if order(v) != order(arg) {
				continue
			}
			c := compare(v, arg)
			if op == "$gt" && c > 0 || op == "$gte" && c >= 0 || op == "$lt" && c < 0 || op == "$lte" && c <= 0 {
				return true, nil
			}
		}
		return false, nil
	case "$in", "$nin":
		list, ok := arg.(bson.A)
		if !ok {
			return false, fmt.Errorf("mongodb: %s takes an array", op)
		}
		in := false
		for _, want := range list {
			matched, err := eq(values, found, want)
			if err != nil {
				return false, err
			}
			if matched {
				in = true
				break
			}
		}
		return in == (op == "$in"), nil
	case "$exists":
		return found == truthy(arg), nil
	case "$type":
		types := bson.A{arg}
		if list, ok := arg.(bson.A); ok {
			types = list
		}
		for _, t := range types {
			name, _ := t.(string)
			if n, ok := integer(t); ok {
				name = typeNumbers[int32(n)]
			}
			for _, v := range values {
				if typeName(v, found) == name || name == "number" && order(v) == 2 {
					return true, nil
				}
			}
		}
		return false, nil
	case "$regex":
		switch re := arg.(type) {
		case string:
			return regexMatch(values, re, options)
		case bson.Regex:
			return regexMatch(values, re.Pattern, re.Options+options)
		}
		return false, fmt.Errorf("mongodb: $regex takes a string or a regex")
	case "$not":
		if re, ok := arg.(bson.Regex); ok {
			matched, err := regexMatch(values, re.Pattern, re.Options)
			return !matched, err
		}
		ops, ok := arg.(bson.D)
		if !ok {
			return false, fmt.Errorf("mongodb: $not takes a regex or a document")
		}
		for _, inner := range ops {
			matched, err := matchOperator(inner.Key, inner.Value, options, values, found)
			if err != nil {
				return false, err
			}
			if !matched {
				return true, nil
			}
		}
		return false, nil
	case "$size":
		n, _ := integer(arg)
		if len(values) > 0 {
			if array, ok := values[0].(bson.A); ok {
				return int64(len(array)) == n, nil
			}
		}
		return false, nil
	case "$all":
		list, _ := arg.(bson.A)
		if len(list) == 0 {
			return false, nil
		}
		for _, want := range list {
			matched, err := eq(values, found, want)
			if err != nil || !matched {
				return false, err
			}
		}
		return true, nil
	case "$elemMatch":
		cond, ok := arg.(bson.D)
		if !ok || len(values) == 0 {
			return false, nil
		}
		array, ok := values[0].(bson.A)
		if !ok {
			return false, nil
		}
		for _, item := range array {
			var matched bool
			var err error
			if isOperatorDoc(cond) {
				matched, err = matchField(bson.D{{Key: "v", Value: item}}, "v", cond)
			} else if sub, ok := item.(bson.D); ok {
				matched, err = matches(sub, cond)
			}
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
		}
		return false, nil
	case "$mod":
		args, _ := arg.(bson.A)
		if len(args) != 2 {
			return false, fmt.Errorf("mongodb: $mod takes [divisor, remainder]")
		}
		divisor, _ := integer(args[0])
		remainder, _ := integer(args[1])
		if divisor == 0 {
			return false, fmt.Errorf("mongodb: $mod divisor can't be 0")
		}
		for _, v := range values {
			if n, ok := number(v); ok && int64(n)%divisor == remainder {
				return true, nil
			}
		}
		return false, nil
	}

	return false, unsupported("the query operator %s", op)
}

var regexps sync.Map

func compileRegex(pattern, options string) (*regexp.Regexp, error) {
	key := options + "/" + pattern
	if re, ok := regexps.Load(key); ok {
		return re.(*regexp.Regexp), nil
	}
	flags := ""
	for _, f := range options {
		if strings.ContainsRune("ims", f) && !strings.ContainsRune(flags, f) {
			flags += string(f)
		}
	}
	source := pattern
	if flags != "" {
		source = "(?" + flags + ")" + pattern
	}
	re, err := regexp.Compile(source)
	if err != nil {
		return nil, fmt.Errorf("mongodb: invalid regular expression %q: %w", pattern, err)
	}
	regexps.Store(key, re)

	return re, nil
}

func regexMatch(values []any, pattern, options string) (bool, error) {
	re, err := compileRegex(pattern, options)
	if err != nil {
		return false, err
	}
	for _, v := range values {
		if s, ok := v.(string); ok && re.MatchString(s) {
			return true, nil
		}
	}

	return false, nil
}
