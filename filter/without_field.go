// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package filter

import (
	"fmt"
	"strings"
)

// FieldRemovalError reports a field reference under OR or NOT that [WithoutField] cannot safely remove.
type FieldRemovalError struct {
	// Field is the requested field path.
	Field string
	// Operator is the outermost OR or NOT enclosing the matching reference.
	Operator Operator
}

// Error implements error.
func (e *FieldRemovalError) Error() string {
	return fmt.Sprintf("cannot remove field %q from a filter under %s", e.Field, e.Operator)
}

// Unwrap returns [ErrUnsupportedOperation].
func (e *FieldRemovalError) Unwrap() error { return ErrUnsupportedOperation }

// WithoutField removes every conjunct that references field or a descendant
// of field from a parsed client filter. Matching is case-sensitive and follows
// [IsFieldPath]: removing "a.b" also removes conditions on "a.b.c", while
// conditions on "a" and "a.bc" still apply. References in either operand or
// in function arguments count. Parentheses follow the parsed tree's grouping.
//
// When a matching reference occurs anywhere under an OR or NOT, WithoutField
// returns a nil node and a [*FieldRemovalError]. Dropping a branch or the
// entire expression there could change the meaning of the surviving conditions.
// OR and NOT expressions with no matching references remain intact.
//
// A nil root or removal of every conjunct returns nil with no error, meaning
// there is no client filter. An invalid field path returns [ErrInvalidExpression].
// WithoutField leaves root untouched and shares retained subtrees with it.
//
// Apply WithoutField before evaluation or translation, to the client AST alone.
// In listing, use it before Schema.Compile adds default equalities and
// ANDs Request.Restriction onto the filter. Request.Cutoff is applied
// separately by the engine alongside the compiled filter.
func WithoutField(root Node, field string) (Node, error) {
	if !IsFieldPath(field) {
		return nil, fmt.Errorf("%w: invalid field path %q", ErrInvalidExpression, field)
	}

	return withoutField(root, field)
}

func withoutField(root Node, field string) (Node, error) {
	if n, ok := root.(*BinaryOpNode); ok && n.Op == OpAnd {
		left, err := withoutField(n.Left, field)
		if err != nil {
			return nil, err
		}

		right, err := withoutField(n.Right, field)
		if err != nil {
			return nil, err
		}

		switch {
		case left == nil:
			return right, nil
		case right == nil:
			return left, nil
		case left == n.Left && right == n.Right:
			return root, nil
		default:
			return &BinaryOpNode{Op: OpAnd, Left: left, Right: right}, nil
		}
	}

	match := func(n Node) bool { return matchesRemovalField(n, field) }
	hasLogic := false
	found := false

	Walk(root, func(n Node) bool {
		switch n := n.(type) {
		case *BinaryOpNode:
			hasLogic = hasLogic || n.Op == OpOr
		case *UnaryOpNode:
			hasLogic = hasLogic || n.Op == OpNot
		case *IdentNode:
			found = found || match(n)
		}

		return !found || !hasLogic
	})

	if !found {
		return root, nil
	}

	if hasLogic {
		if err := checkRemovalLogic(root, field, match); err != nil {
			return nil, err
		}
	}

	return nil, nil //nolint:nilnil // no client predicate remains
}

func matchesRemovalField(n Node, field string) bool {
	ident, ok := n.(*IdentNode)
	if !ok {
		return false
	}

	rest, ok := strings.CutPrefix(ident.Name, field)

	return ok && (rest == "" || rest[0] == '.')
}

// checkRemovalLogic is only needed for a conjunct with both a reference and an
// OR or NOT. A single search of each outermost logical subtree is enough.
func checkRemovalLogic(root Node, field string, match func(Node) bool) error {
	switch n := root.(type) {
	case *BinaryOpNode:
		if n.Op == OpOr {
			return checkRemovalSubtree(n, field, n.Op, match)
		}
	case *UnaryOpNode:
		if n.Op == OpNot {
			return checkRemovalSubtree(n, field, n.Op, match)
		}
	}

	for child := range root.Children() {
		if child != nil {
			if err := checkRemovalLogic(child, field, match); err != nil {
				return err
			}
		}
	}

	return nil
}

func checkRemovalSubtree(root Node, field string, op Operator, match func(Node) bool) error {
	if !walk(root, func(n Node) bool { return !match(n) }) {
		return &FieldRemovalError{Field: field, Operator: op}
	}

	return nil
}
