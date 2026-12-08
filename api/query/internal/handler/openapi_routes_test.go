package handler

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	specFile            = "../../../../docs/api/openapi.yaml"
	queryModuleRoot     = "../.."
	commonModuleRoot    = "../../../common"
	nestSourceRoot      = "../../../observability/src"
	jobsSourceFile      = "../../../common/internal/jobs/handler.go"
	analyticsSourceRoot = "../../../analytics"
	probeSourceFile     = "../../../../functions/probe/main.py"
)

var httpMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"}

type openAPIDoc struct {
	Paths      map[string]map[string]any `yaml:"paths"`
	Components struct {
		Schemas         map[string]any `yaml:"schemas"`
		Parameters      map[string]any `yaml:"parameters"`
		Responses       map[string]any `yaml:"responses"`
		RequestBodies   map[string]any `yaml:"requestBodies"`
		Headers         map[string]any `yaml:"headers"`
		SecuritySchemes map[string]any `yaml:"securitySchemes"`
	} `yaml:"components"`
}

func TestOpenAPICoversAllRegisteredRoutes(t *testing.T) {
	effectivePatterns := map[string]string{"jobs.Path": jobRoutePattern(t)}
	routes := map[string]bool{}
	for _, file := range goRouteFiles(t) {
		collectRoutes(t, file, effectivePatterns, routes)
	}
	for _, file := range nestControllerFiles(t) {
		collectNestRoutes(t, file, routes)
	}
	analyticsRoutes := 0
	for _, file := range pythonRouteFiles(t, analyticsSourceRoot) {
		analyticsRoutes += collectFastAPIRoutes(t, file, routes)
	}
	if analyticsRoutes == 0 {
		t.Fatalf("no FastAPI routes discovered under %s; check discovery roots", analyticsSourceRoot)
	}
	collectFunctionFrameworkRoutes(t, probeSourceFile, routes)

	data, err := os.ReadFile(specFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIDoc
	var root any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	methods := map[string]bool{}
	for _, method := range httpMethods {
		methods[method] = true
	}
	spec := map[string]bool{}
	for path, item := range doc.Paths {
		for method := range item {
			if methods[strings.ToUpper(method)] {
				spec[strings.ToUpper(method)+" "+path] = true
			}
		}
	}

	components := map[string]map[string]any{
		"schemas":         doc.Components.Schemas,
		"parameters":      doc.Components.Parameters,
		"responses":       doc.Components.Responses,
		"requestBodies":   doc.Components.RequestBodies,
		"headers":         doc.Components.Headers,
		"securitySchemes": doc.Components.SecuritySchemes,
	}
	refs := map[string]bool{}
	securityNames := map[string]bool{}
	invalidRefs := map[string]bool{}
	collectReferences(root, refs, securityNames, invalidRefs)

	var missing, undocumented, badRefs, badSecurity, unused []string
	for ref := range invalidRefs {
		badRefs = append(badRefs, ref)
	}
	for route := range routes {
		if !spec[route] {
			missing = append(missing, route)
		}
	}
	for route := range spec {
		if !routes[route] {
			undocumented = append(undocumented, route)
		}
	}
	usedComponents := map[string]bool{}
	for ref := range refs {
		if !strings.HasPrefix(ref, "#/") {
			badRefs = append(badRefs, "external or malformed $ref: "+ref)
			continue
		}
		if _, ok := resolveLocalRef(root, ref); !ok {
			badRefs = append(badRefs, "unresolved $ref: "+ref)
			continue
		}
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		if len(parts) >= 3 && parts[0] == "components" {
			name, ok := decodeRefToken(parts[2])
			if !ok {
				badRefs = append(badRefs, "invalid JSON Pointer escape in $ref: "+ref)
				continue
			}
			usedComponents[parts[1]+"/"+name] = true
		}
	}
	for name := range securityNames {
		usedComponents["securitySchemes/"+name] = true
		if _, ok := doc.Components.SecuritySchemes[name]; !ok {
			badSecurity = append(badSecurity, name)
		}
	}
	for kind, values := range components {
		for name := range values {
			if !usedComponents[kind+"/"+name] {
				unused = append(unused, kind+"/"+name)
			}
		}
	}
	sort.Strings(missing)
	sort.Strings(undocumented)
	sort.Strings(badRefs)
	sort.Strings(badSecurity)
	sort.Strings(unused)
	if len(missing) > 0 {
		t.Errorf("routes missing from the OpenAPI spec:\n%s", strings.Join(missing, "\n"))
	}
	if len(undocumented) > 0 {
		t.Errorf("spec paths with no registered route:\n%s", strings.Join(undocumented, "\n"))
	}
	if len(badRefs) > 0 {
		t.Errorf("OpenAPI has invalid references:\n%s", strings.Join(badRefs, "\n"))
	}
	if len(badSecurity) > 0 {
		t.Errorf("OpenAPI security requirements reference undefined schemes:\n%s", strings.Join(badSecurity, "\n"))
	}
	if len(unused) > 0 {
		t.Errorf("OpenAPI components are never referenced:\n%s", strings.Join(unused, "\n"))
	}
}

func collectReferences(value any, refs, securityNames, invalidRefs map[string]bool) {
	collectReferencesAt(value, "$", refs, securityNames, invalidRefs)
}

func collectReferencesAt(value any, location string, refs, securityNames, invalidRefs map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			path := location + "." + key
			if key == "$ref" {
				ref, ok := item.(string)
				if !ok {
					invalidRefs[path+" $ref value is not a string"] = true
				} else {
					refs[ref] = true
				}
			}
			if key == "security" && isOperationLocation(location) {
				requirements, ok := item.([]any)
				if !ok {
					invalidRefs[path+" security value is not a list"] = true
				}
				for _, requirement := range requirements {
					names, ok := requirement.(map[string]any)
					if !ok {
						invalidRefs[path+" security requirement is not an object"] = true
						continue
					}
					for name := range names {
						securityNames[name] = true
					}
				}
			}
			collectReferencesAt(item, path, refs, securityNames, invalidRefs)
		}
	case []any:
		for i, item := range v {
			collectReferencesAt(item, location+"["+strconv.Itoa(i)+"]", refs, securityNames, invalidRefs)
		}
	}
}

func isOperationLocation(location string) bool {
	segments := strings.Split(location, ".")
	return len(segments) >= 4 && segments[1] == "paths" && isHTTPMethod(segments[len(segments)-1])
}

func resolveLocalRef(root any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	var current any = root
	for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		name, ok := decodeRefToken(token)
		if !ok {
			return nil, false
		}
		switch v := current.(type) {
		case map[string]any:
			next, found := v[name]
			if !found {
				return nil, false
			}
			current = next
		case []any:
			if !canonicalIndex(name) {
				return nil, false
			}
			index, err := strconv.Atoi(name)
			if err != nil || index >= len(v) {
				return nil, false
			}
			current = v[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func decodeRefToken(token string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(token); i++ {
		if token[i] != '~' {
			out.WriteByte(token[i])
			continue
		}
		if i+1 >= len(token) {
			return "", false
		}
		switch token[i+1] {
		case '0':
			out.WriteByte('~')
		case '1':
			out.WriteByte('/')
		default:
			return "", false
		}
		i++
	}
	return out.String(), true
}

func canonicalIndex(value string) bool {
	if value == "0" {
		return true
	}
	if value == "" || value[0] == '0' {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func pythonRouteFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	decorator := regexp.MustCompile(`@[A-Za-z_][A-Za-z0-9_]*\.(get|post|put|patch|delete|options|head|route)\s*\(`)
	nonDecorator := regexp.MustCompile(`\.(add_api_route|add_route|add_websocket_route|route)\s*\(`)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".py") || strings.HasSuffix(path, "_test.py") ||
			strings.HasPrefix(entry.Name(), "test_") || strings.Contains(path, "__pycache__") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if decorator.Match(data) || nonDecorator.Match(data) || regexp.MustCompile(`\b(?:FastAPI|APIRouter)\s*\(`).Match(data) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

func collectFastAPIRoutes(t *testing.T, file string, routes map[string]bool) int {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	routerCall := regexp.MustCompile(`\b(?:include_router|APIRouter)\s*\(`)
	prefix := regexp.MustCompile(`\bprefix\s*=`)
	for _, bounds := range routerCall.FindAllIndex(data, -1) {
		open := bounds[1] - 1
		if prefix.MatchString(callArguments(data, open)) {
			t.Fatalf("router prefix in %s is not understood by route discovery; add the routes explicitly to the drift guard", file)
		}
	}
	nonDecorator := regexp.MustCompile(`\.(add_api_route|add_route|add_websocket_route|route)\s*\(`)
	if nonDecorator.Match(data) || regexp.MustCompile(`@[A-Za-z_][A-Za-z0-9_]*\.route\s*\(`).Match(data) {
		t.Fatalf("non-decorator route registration in %s is not understood by route discovery; add the route explicitly to the drift guard", file)
	}
	decorator := regexp.MustCompile(`@[A-Za-z_][A-Za-z0-9_]*\.(get|post|put|patch|delete|options|head)\s*\(\s*['"]([^'"]+)['"]`)
	matches := decorator.FindAllSubmatch(data, -1)
	for _, match := range matches {
		addMethodRoute(t, routes, string(match[1]), string(match[2]))
	}
	if len(matches) == 0 && regexp.MustCompile(`\b(?:FastAPI|APIRouter)\s*\(`).Match(data) {
		t.Fatalf("a FastAPI app or router in %s registered no routes understood by the drift guard", file)
	}
	return len(matches)
}

func callArguments(data []byte, open int) string {
	depth, quote := 0, byte(0)
	escaped := false
	for i := open; i < len(data); i++ {
		c := data[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return string(data[open+1 : i])
			}
		}
	}
	return string(data[open+1:])
}

func collectFunctionFrameworkRoutes(t *testing.T, file string, routes map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`@functions_framework\.http`).Match(data) {
		t.Fatalf("no functions_framework.http entry point in %s", file)
	}
	count, handledChecks := 0, 0
	membership := regexp.MustCompile(`request\.path\s+in`)
	methodEqual := regexp.MustCompile(`request\.method\s*==\s*['"]([A-Z]+)['"]`)
	quotedPath := regexp.MustCompile(`['"](/[^'"]+)['"]`)
	for _, line := range strings.Split(string(data), "\n") {
		if !membership.MatchString(line) {
			continue
		}
		method := methodEqual.FindStringSubmatch(line)
		if method == nil {
			continue
		}
		handledChecks++
		for _, path := range quotedPath.FindAllStringSubmatch(line, -1) {
			addMethodRoute(t, routes, method[1], path[1])
			count++
		}
	}
	methodGuard := regexp.MustCompile(`request\.method\s*!=\s*['"]([A-Z]+)['"]`)
	pathEqual := regexp.MustCompile(`request\.path\s*==\s*['"]([^'"]+)['"]`)
	for _, match := range pathEqual.FindAllSubmatchIndex(data, -1) {
		path := string(data[match[2]:match[3]])
		method := ""
		for _, guard := range methodGuard.FindAllSubmatch(data[:match[0]], -1) {
			method = string(guard[1])
		}
		if method == "" {
			t.Fatalf("cannot resolve method for probe path %s in %s", path, file)
		}
		addMethodRoute(t, routes, method, path)
		count++
		handledChecks++
	}
	pathChecks := len(regexp.MustCompile(`request\.path\b`).FindAll(data, -1))
	if handledChecks != pathChecks {
		t.Fatalf("probe discovery handled %d of %d request.path checks in %s; update the guard for the new style", handledChecks, pathChecks, file)
	}
	if count == 0 {
		t.Fatalf("no functions-framework routes discovered in %s", file)
	}
}

func toSlice(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

func jobRoutePattern(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(jobsSourceFile)
	if err != nil {
		t.Fatal(err)
	}
	path := regexp.MustCompile(`\bPath\s*=\s*"([^"]*)"`).FindSubmatch(data)
	if path == nil {
		t.Fatalf("cannot resolve jobs.Path in %s", jobsSourceFile)
	}
	method := regexp.MustCompile(`r\.Method\s*!=\s*http\.Method([A-Za-z]+)`).FindSubmatch(data)
	if method == nil {
		t.Fatalf("cannot resolve jobs method in %s", jobsSourceFile)
	}
	return strings.ToUpper(string(method[1])) + " " + strings.TrimSuffix(string(path[1]), "/") + "/{name}"
}

func goRouteFiles(t *testing.T) []string {
	t.Helper()
	roots := []string{queryModuleRoot, commonModuleRoot}
	seen := map[string]bool{}
	for _, root := range roots {
		rootCount := 0
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				seen[path] = true
				rootCount++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if rootCount == 0 {
			t.Fatalf("no Go source files discovered under %s; check discovery roots", root)
		}
	}
	files := make([]string, 0, len(seen))
	for file := range seen {
		files = append(files, file)
	}
	sort.Strings(files)
	return files
}

func nestControllerFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	controller := regexp.MustCompile(`@Controller\s*\(`)
	err := filepath.WalkDir(nestSourceRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".ts") || isNestNonSource(path) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if controller.Match(stripTSComments(data)) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no Nest controllers found")
	}
	sort.Strings(files)
	return files
}

func collectRoutes(t *testing.T, file string, effectivePatterns map[string]string, routes map[string]bool) {
	t.Helper()
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	hasRegister := false
	for _, decl := range node.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "Register" {
			hasRegister = true
		}
	}
	skip := map[*ast.FuncLit]bool{}
	for _, decl := range node.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.FuncLit:
				if skip[v] {
					return false
				}
			case *ast.AssignStmt:
				if len(v.Rhs) == 1 {
					markHelperLiterals(skip, v.Lhs, v.Rhs)
				}
			case *ast.ValueSpec:
				for i, name := range v.Names {
					if (name.Name == "get" || name.Name == "write") && i < len(v.Values) {
						if lit, ok := v.Values[i].(*ast.FuncLit); ok {
							skip[lit] = true
						}
					}
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			callee := calleeName(call.Fun)
			if isHandleCallee(callee) {
				pattern, ok := constString(call.Args[0], effectivePatterns)
				if !ok {
					t.Errorf("cannot resolve route pattern in %s: %s", file, exprString(call.Args[0]))
					return true
				}
				if isRoutePattern(pattern) {
					addRoute(t, routes, pattern)
				} else if strings.HasPrefix(strings.TrimSpace(pattern), "/") {
					for _, method := range httpMethods {
						addRoute(t, routes, method+" "+strings.TrimSpace(pattern))
					}
				}
				return true
			}
			if !hasRegister {
				return true
			}
			switch callee {
			case "get":
				pattern, ok := constString(call.Args[0], effectivePatterns)
				if !ok {
					t.Errorf("cannot resolve route pattern in %s: %s", file, exprString(call.Args[0]))
					return true
				}
				addMethodRoute(t, routes, "GET", pattern)
			case "write":
				if len(call.Args) < 2 {
					return true
				}
				method, okMethod := constString(call.Args[0], effectivePatterns)
				pattern, okPattern := constString(call.Args[1], effectivePatterns)
				if !okMethod || !okPattern {
					t.Errorf("cannot resolve route registration in %s: %s", file, exprString(call))
					return true
				}
				addMethodRoute(t, routes, method, pattern)
			}
			return true
		})
	}
}

func markHelperLiterals(skip map[*ast.FuncLit]bool, lhs, rhs []ast.Expr) {
	if len(rhs) != 1 {
		return
	}
	lit, ok := rhs[0].(*ast.FuncLit)
	if !ok {
		return
	}
	for _, item := range lhs {
		if id, ok := item.(*ast.Ident); ok && (id.Name == "get" || id.Name == "write") {
			skip[lit] = true
		}
	}
}

func isHandleCallee(name string) bool {
	return name == "Handle" || name == "HandleFunc" || strings.HasSuffix(name, ".Handle") || strings.HasSuffix(name, ".HandleFunc")
}

func calleeName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		if x, ok := v.X.(*ast.Ident); ok {
			return x.Name + "." + v.Sel.Name
		}
	}
	return ""
}

func constString(e ast.Expr, effectivePatterns map[string]string) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(v.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "", false
		}
		left, okLeft := constString(v.X, effectivePatterns)
		right, okRight := constString(v.Y, effectivePatterns)
		return left + right, okLeft && okRight
	case *ast.Ident:
		if pattern, found := effectivePatterns[v.Name]; found {
			return pattern, true
		}
	case *ast.SelectorExpr:
		if x, ok := v.X.(*ast.Ident); ok {
			if pattern, found := effectivePatterns[x.Name+"."+v.Sel.Name]; found {
				return pattern, true
			}
		}
	}
	return "", false
}

func exprString(e ast.Expr) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), e); err != nil {
		return "unprintable expression"
	}
	return buf.String()
}

func collectNestRoutes(t *testing.T, file string, routes map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data = stripTSComments(data)
	controllers := regexp.MustCompile(`(?s)@Controller\s*\(([^)]*)\)`).FindAllSubmatchIndex(data, -1)
	if len(controllers) == 0 {
		t.Fatalf("no @Controller decorator in %s", file)
	}
	decorators := regexp.MustCompile(`(?s)@(Get|Post|Put|Patch|Delete|Options|Head|All)(?:\s*\(([^)]*)\))?`)
	for i, controller := range controllers {
		prefix := nestPathArg(t, file, string(data[controller[2]:controller[3]]), "@Controller")
		end := len(data)
		if i+1 < len(controllers) {
			end = controllers[i+1][0]
		}
		for _, match := range decorators.FindAllSubmatch(data[controller[1]:end], -1) {
			name := string(match[1])
			path := nestPathArg(t, file, string(match[2]), "@"+name)
			names := []string{strings.ToUpper(name)}
			if strings.EqualFold(name, "All") {
				names = httpMethods
			}
			for _, method := range names {
				routes[method+" "+joinNestPath(prefix, path)] = true
			}
		}
	}
}

func isNestNonSource(path string) bool {
	return strings.HasSuffix(path, ".d.ts") || strings.HasSuffix(path, ".spec.ts") || strings.HasSuffix(path, ".test.ts")
}

func stripTSComments(data []byte) []byte {
	out := make([]byte, 0, len(data))
	line, block := false, false
	var quote byte
	escaped := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if line {
			if c == '\n' {
				line = false
				out = append(out, c)
			}
			continue
		}
		if block {
			if c == '*' && i+1 < len(data) && data[i+1] == '/' {
				block = false
				i++
			}
			continue
		}
		if quote != 0 {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '/' && i+1 < len(data) {
			switch data[i+1] {
			case '/':
				line = true
				i++
				continue
			case '*':
				block = true
				i++
				continue
			}
		}
		if c == '"' || c == '\'' || c == '`' {
			quote = c
		}
		out = append(out, c)
	}
	return out
}

func nestPathArg(t *testing.T, file, arg, decorator string) string {
	t.Helper()
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return ""
	}
	if isTSQuote(arg[0]) {
		for i := 1; i < len(arg); i++ {
			if arg[i] == '\\' {
				i++
				continue
			}
			if arg[i] == arg[0] {
				return arg[1:i]
			}
		}
	} else if comma := strings.Index(arg, ","); comma >= 0 {
		arg = strings.TrimSpace(arg[:comma])
	}
	t.Errorf("cannot resolve %s path in %s: %s", decorator, file, arg)
	return ""
}

func isTSQuote(c byte) bool {
	return c == '"' || c == '\'' || c == '`'
}

func joinNestPath(prefix, path string) string {
	return "/" + strings.Trim(strings.TrimSpace(prefix)+"/"+strings.TrimSpace(path), "/")
}

func isRoutePattern(pattern string) bool {
	parts := strings.Fields(strings.TrimSpace(pattern))
	return len(parts) >= 2 && isHTTPMethod(parts[0]) && strings.HasPrefix(parts[1], "/")
}

func isHTTPMethod(method string) bool {
	for _, candidate := range httpMethods {
		if strings.EqualFold(method, candidate) {
			return true
		}
	}
	return false
}

func addMethodRoute(t *testing.T, routes map[string]bool, method, pattern string) {
	t.Helper()
	pattern = strings.TrimSpace(pattern)
	if !isRoutePattern(pattern) {
		pattern = strings.ToUpper(method) + " " + pattern
	}
	addRoute(t, routes, pattern)
}

func addRoute(t *testing.T, routes map[string]bool, pattern string) {
	t.Helper()
	if !isRoutePattern(pattern) {
		t.Fatalf("route pattern %q has no method and path", pattern)
	}
	parts := strings.Fields(strings.TrimSpace(pattern))
	routes[strings.ToUpper(parts[0])+" "+strings.Join(parts[1:], " ")] = true
}
