package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// TestExecuteActsOnGkeAsTheOperator covers the plugin run by a person against a
// control plane hosted on GKE. tptctl declares itself an operator, but it
// starts a plugin as a separate process, and a process that does not say so is
// held to the controllers' policy: it never uses a gcloud login, and for a
// genesis control plane, whose GCP provider stores no credentials, it fails
// with "cannot authenticate to it".
//
// The control plane's install job runs this same binary as the controller's
// service account. It is not a person, so it keeps the controller policy: the
// call is made when the job's environment variable is unset, and skipped when
// it is set.
//
// Which caller a process is lives in an unexported variable of the kube
// package, so this reads root.go instead of observing it. It checks that
// Execute makes the call before it runs any command, and that the condition
// around it is exactly `os.Getenv(tp_installer.ModuleInstallJobEnv) == ""`.
// Which way the comparison goes matters as much as what it names: reversed, a
// person would be held to the controller policy and the install job would not.
func TestExecuteActsOnGkeAsTheOperator(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "root.go", nil, 0)
	if err != nil {
		t.Fatalf("failed to parse root.go: %v", err)
	}

	var execute *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "Execute" {
			execute = fn
		}
	}
	if execute == nil {
		t.Fatal("Execute not found in root.go")
	}

	var operatorCall *ast.IfStmt // the guard that holds the call
	var operatorCallPos token.Pos
	var rootExecutePos token.Pos
	for _, stmt := range execute.Body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.IfStmt:
				if operatorCall == nil && containsCall(node.Body, "kube", "AuthenticateToGkeAsOperator") {
					operatorCall = node
				}
			case *ast.CallExpr:
				if isSelector(node.Fun, "kube", "AuthenticateToGkeAsOperator") && !operatorCallPos.IsValid() {
					operatorCallPos = node.Pos()
				}
				if isSelector(node.Fun, "rootCmd", "Execute") && !rootExecutePos.IsValid() {
					rootExecutePos = node.Pos()
				}
			}
			return true
		})
	}

	if !operatorCallPos.IsValid() {
		t.Fatal("Execute does not call kube.AuthenticateToGkeAsOperator(): " +
			"a person running the plugin cannot act on a GKE cluster with their own Google credentials")
	}
	if !rootExecutePos.IsValid() {
		t.Fatal("Execute does not run rootCmd")
	}
	if operatorCallPos > rootExecutePos {
		t.Error("kube.AuthenticateToGkeAsOperator() is called after rootCmd.Execute(): " +
			"it has to be declared before any command connects to a cluster")
	}

	if operatorCall == nil {
		t.Fatal("kube.AuthenticateToGkeAsOperator() is not guarded: the install job " +
			"runs this binary as the controller's service account and must keep the controller policy")
	}
	if !isJobEnvUnset(operatorCall.Cond) {
		t.Error("kube.AuthenticateToGkeAsOperator() must be guarded by " +
			`os.Getenv(tp_installer.ModuleInstallJobEnv) == "": ` +
			"a person, where the install job variable is unset, is the operator, " +
			"and the install job, where it is set, is not")
	}
}

// isSelector reports whether expr is the selector pkg.name.
func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == pkg
}

// containsCall reports whether node contains a call to pkg.name.
func containsCall(node ast.Node, pkg, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isSelector(call.Fun, pkg, name) {
			found = true
		}
		return !found
	})
	return found
}

// isJobEnvUnset reports whether cond is
// os.Getenv(tp_installer.ModuleInstallJobEnv) == "", with the operands in
// either order. Any other comparison, or a negation, is not the same guard.
func isJobEnvUnset(cond ast.Expr) bool {
	bin, ok := cond.(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	return (isJobEnvLookup(bin.X) && isEmptyString(bin.Y)) ||
		(isJobEnvLookup(bin.Y) && isEmptyString(bin.X))
}

// isJobEnvLookup reports whether expr is
// os.Getenv(tp_installer.ModuleInstallJobEnv).
func isJobEnvLookup(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || !isSelector(call.Fun, "os", "Getenv") || len(call.Args) != 1 {
		return false
	}
	return isSelector(call.Args[0], "tp_installer", "ModuleInstallJobEnv")
}

// isEmptyString reports whether expr is the empty string literal.
func isEmptyString(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	value, err := strconv.Unquote(lit.Value)
	return err == nil && value == ""
}
