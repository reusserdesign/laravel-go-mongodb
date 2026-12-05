package memory

import (
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// missing marks a field reference that resolved to nothing, which $set and
// $project leave out, and $ifNull replaces.
type missingValue struct{}

var missing = missingValue{}

func present(v any) any {
	if v == missing {
		return nil
	}

	return v
}

// eval evaluates an aggregation expression against root.
func eval(expr any, root bson.D) (any, error) {
	switch t := expr.(type) {
	case string:
		if strings.HasPrefix(t, "$$") {
			name, path, _ := strings.Cut(t[2:], ".")
			var v any
			switch name {
			case "ROOT", "CURRENT":
				v = root
			case "NOW":
				v = bson.NewDateTimeFromTime(time.Now())
			case "REMOVE":
				return missing, nil
			default:
				return nil, unsupported("the variable $$%s", name)
			}
			if path == "" {
				return v, nil
			}
			if found, ok := resolve(v, path); ok {
				return found, nil
			}
			return missing, nil
		}
		if strings.HasPrefix(t, "$") {
			if found, ok := resolve(root, t[1:]); ok {
				return found, nil
			}
			return missing, nil
		}
		return t, nil
	case bson.A:
		out := make(bson.A, len(t))
		for i, item := range t {
			v, err := eval(item, root)
			if err != nil {
				return nil, err
			}
			out[i] = present(v)
		}
		return out, nil
	case bson.D:
		if len(t) == 1 && strings.HasPrefix(t[0].Key, "$") {
			return operator(t[0].Key, t[0].Value, root)
		}
		out := make(bson.D, 0, len(t))
		for _, e := range t {
			v, err := eval(e.Value, root)
			if err != nil {
				return nil, err
			}
			if v != missing {
				out = append(out, bson.E{Key: e.Key, Value: v})
			}
		}
		return out, nil
	}

	return expr, nil
}

func args(arg any, root bson.D) (bson.A, error) {
	list, ok := arg.(bson.A)
	if !ok {
		list = bson.A{arg}
	}
	out := make(bson.A, len(list))
	for i, item := range list {
		v, err := eval(item, root)
		if err != nil {
			return nil, err
		}
		out[i] = present(v)
	}

	return out, nil
}

func dateOf(v any) (time.Time, bool) {
	switch d := v.(type) {
	case bson.DateTime:
		return d.Time().UTC(), true
	case bson.ObjectID:
		return d.Timestamp().UTC(), true
	}

	return time.Time{}, false
}

func operator(op string, arg any, root bson.D) (any, error) {
	switch op {
	case "$literal":
		return arg, nil
	case "$eq", "$ne", "$gt", "$gte", "$lt", "$lte", "$cmp":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		if len(a) != 2 {
			return nil, fmt.Errorf("mongodb: %s takes two arguments", op)
		}
		c := compare(a[0], a[1])
		switch op {
		case "$eq":
			return c == 0, nil
		case "$ne":
			return c != 0, nil
		case "$gt":
			return c > 0, nil
		case "$gte":
			return c >= 0, nil
		case "$lt":
			return c < 0, nil
		case "$lte":
			return c <= 0, nil
		}
		return int32(c), nil
	case "$and", "$or":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		for _, v := range a {
			if truthy(v) == (op == "$or") {
				return op == "$or", nil
			}
		}
		return op == "$and", nil
	case "$not":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		return len(a) == 0 || !truthy(a[0]), nil
	case "$cond":
		var cond, then, otherwise any
		switch c := arg.(type) {
		case bson.D:
			cond, _ = get(c, "if")
			then, _ = get(c, "then")
			otherwise, _ = get(c, "else")
		case bson.A:
			if len(c) != 3 {
				return nil, fmt.Errorf("mongodb: $cond takes three arguments")
			}
			cond, then, otherwise = c[0], c[1], c[2]
		}
		v, err := eval(cond, root)
		if err != nil {
			return nil, err
		}
		if truthy(present(v)) {
			return eval(then, root)
		}
		return eval(otherwise, root)
	case "$ifNull":
		list, _ := arg.(bson.A)
		for i, item := range list {
			v, err := eval(item, root)
			if err != nil {
				return nil, err
			}
			if i == len(list)-1 {
				return v, nil
			}
			if v != missing && v != nil {
				return v, nil
			}
		}
		return nil, nil
	case "$add", "$subtract", "$multiply", "$divide", "$mod":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		return arithmetic(op, a)
	case "$size":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		array, ok := a[0].(bson.A)
		if !ok {
			return nil, fmt.Errorf("mongodb: $size takes an array")
		}
		return int32(len(array)), nil
	case "$year", "$month", "$dayOfMonth", "$hour", "$minute", "$second", "$dayOfWeek", "$dayOfYear":
		if d, ok := arg.(bson.D); ok {
			arg, _ = get(d, "date")
		}
		v, err := eval(arg, root)
		if err != nil {
			return nil, err
		}
		t, ok := dateOf(v)
		if !ok {
			return nil, nil
		}
		return int32(map[string]int{
			"$year": t.Year(), "$month": int(t.Month()), "$dayOfMonth": t.Day(), "$hour": t.Hour(),
			"$minute": t.Minute(), "$second": t.Second(), "$dayOfWeek": int(t.Weekday()) + 1, "$dayOfYear": t.YearDay(),
		}[op]), nil
	case "$dateToString":
		d, _ := arg.(bson.D)
		date, _ := get(d, "date")
		format, _ := get(d, "format")
		v, err := eval(date, root)
		if err != nil {
			return nil, err
		}
		t, ok := dateOf(v)
		if !ok {
			return nil, nil
		}
		f, _ := format.(string)
		if f == "" {
			f = "%Y-%m-%dT%H:%M:%S.%LZ"
		}
		return strftime(f, t), nil
	case "$type":
		if l, ok := arg.(bson.A); ok && len(l) == 1 {
			arg = l[0]
		}
		v, err := eval(arg, root)
		if err != nil {
			return nil, err
		}
		return typeName(present(v), v != missing), nil
	case "$objectToArray":
		v, err := eval(arg, root)
		if err != nil {
			return nil, err
		}
		d, ok := v.(bson.D)
		if !ok {
			return nil, nil
		}
		out := make(bson.A, len(d))
		for i, e := range d {
			out[i] = bson.D{{Key: "k", Value: e.Key}, {Key: "v", Value: e.Value}}
		}
		return out, nil
	case "$concat":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		var b strings.Builder
		for _, v := range a {
			s, ok := v.(string)
			if !ok {
				return nil, nil
			}
			b.WriteString(s)
		}
		return b.String(), nil
	case "$toString":
		v, err := eval(arg, root)
		if err != nil {
			return nil, err
		}
		switch s := v.(type) {
		case bson.ObjectID:
			return s.Hex(), nil
		case string:
			return s, nil
		case nil, missingValue:
			return nil, nil
		}
		return fmt.Sprint(v), nil
	case "$in":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		list, _ := a[1].(bson.A)
		for _, item := range list {
			if equal(item, a[0]) {
				return true, nil
			}
		}
		return false, nil
	case "$arrayElemAt":
		a, err := args(arg, root)
		if err != nil {
			return nil, err
		}
		list, _ := a[0].(bson.A)
		i, _ := integer(a[1])
		if i < 0 {
			i += int64(len(list))
		}
		if i < 0 || i >= int64(len(list)) {
			return missing, nil
		}
		return list[i], nil
	case "$sum", "$avg", "$min", "$max":
		v, err := eval(arg, root)
		if err != nil {
			return nil, err
		}
		list, ok := v.(bson.A)
		if !ok {
			list = bson.A{present(v)}
		}
		acc := newAccumulator(op[1:])
		for _, item := range list {
			acc.add(item)
		}
		return acc.result(), nil
	case "$meta":
		return nil, nil
	}

	return nil, unsupported("the expression operator %s", op)
}

func arithmetic(op string, a bson.A) (any, error) {
	if len(a) == 0 {
		return int32(0), nil
	}
	for _, v := range a {
		if v == nil {
			return nil, nil
		}
	}
	if op == "$add" {
		if d, ok := a[0].(bson.DateTime); ok {
			total := int64(d)
			for _, v := range a[1:] {
				n, _ := number(v)
				total += int64(n)
			}
			return bson.DateTime(total), nil
		}
	}
	result := a[0]
	for _, v := range a[1:] {
		var err error
		if result, err = combine(op, result, v); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// combine applies op to two numbers, keeping integers as integers as
// MongoDB does.
func combine(op string, x, y any) (any, error) {
	xi, xInt := integer(x)
	yi, yInt := integer(y)
	_, x32 := x.(int32)
	_, y32 := y.(int32)
	if xInt && yInt && op != "$divide" {
		var r int64
		switch op {
		case "$add":
			r = xi + yi
		case "$subtract":
			r = xi - yi
		case "$multiply":
			r = xi * yi
		case "$mod":
			if yi == 0 {
				return nil, fmt.Errorf("mongodb: can't $mod by 0")
			}
			r = xi % yi
		}
		if x32 && y32 && r >= -1<<31 && r < 1<<31 {
			return int32(r), nil
		}
		return r, nil
	}
	xf, ok1 := number(x)
	yf, ok2 := number(y)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("mongodb: %s takes numbers, but got %T and %T", op, x, y)
	}
	switch op {
	case "$add":
		return xf + yf, nil
	case "$subtract":
		return xf - yf, nil
	case "$multiply":
		return xf * yf, nil
	case "$divide":
		if yf == 0 {
			return nil, fmt.Errorf("mongodb: can't $divide by 0")
		}
		return xf / yf, nil
	}

	return nil, fmt.Errorf("mongodb: %s takes integers", op)
}

func strftime(format string, t time.Time) string {
	replacer := strings.NewReplacer(
		"%Y", fmt.Sprintf("%04d", t.Year()),
		"%m", fmt.Sprintf("%02d", t.Month()),
		"%d", fmt.Sprintf("%02d", t.Day()),
		"%H", fmt.Sprintf("%02d", t.Hour()),
		"%M", fmt.Sprintf("%02d", t.Minute()),
		"%S", fmt.Sprintf("%02d", t.Second()),
		"%L", fmt.Sprintf("%03d", t.Nanosecond()/1e6),
		"%j", fmt.Sprintf("%03d", t.YearDay()),
		"%%", "%",
	)

	return replacer.Replace(format)
}

// accumulator folds values the way a $group accumulator does.
type accumulator struct {
	op     string
	sum    any
	count  int
	value  any
	set    bool
	values bson.A
}

func newAccumulator(op string) *accumulator {
	return &accumulator{op: op, sum: int32(0)}
}

func (a *accumulator) add(v any) {
	v = present(v)
	switch a.op {
	case "sum", "avg":
		if _, ok := number(v); !ok {
			return
		}
		a.sum, _ = combine("$add", a.sum, v)
		a.count++
	case "min", "max":
		if v == nil {
			return
		}
		if !a.set || a.op == "min" && compare(v, a.value) < 0 || a.op == "max" && compare(v, a.value) > 0 {
			a.value, a.set = v, true
		}
	case "first":
		if !a.set {
			a.value, a.set = v, true
		}
	case "last":
		a.value, a.set = v, true
	case "push":
		a.values = append(a.values, v)
	case "addToSet":
		for _, existing := range a.values {
			if equal(existing, v) {
				return
			}
		}
		a.values = append(a.values, v)
	case "count":
		a.count++
	}
}

func (a *accumulator) result() any {
	switch a.op {
	case "sum":
		return a.sum
	case "avg":
		if a.count == 0 {
			return nil
		}
		total, _ := number(a.sum)
		return total / float64(a.count)
	case "push", "addToSet":
		if a.values == nil {
			return bson.A{}
		}
		return a.values
	case "count":
		return int32(a.count)
	}

	return a.value
}
