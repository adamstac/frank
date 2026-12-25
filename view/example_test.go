package view_test

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"

	"frankgo.dev/frank/view"
)

func Example() {
	type order struct{ Title string }

	templates, err := template.New("orders.html").Parse(
		`{{define "row"}}<li>{{.Title}}</li>{{end}}<ul>{{range .}}{{template "row" .}}{{end}}</ul>`)
	if err != nil {
		fmt.Println(err)
		return
	}
	renderer, err := view.New(templates)
	if err != nil {
		fmt.Println(err)
		return
	}

	page := httptest.NewRecorder()
	if err := renderer.Render(page, http.StatusOK, "orders.html", []order{{"Tea"}, {"Jam"}}); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(page.Code, page.Body)

	unknownName := renderer.Render(httptest.NewRecorder(), http.StatusOK, "orders", nil)
	fmt.Println(unknownName)

	wrongData := renderer.Render(httptest.NewRecorder(), http.StatusOK, "orders.html", []string{"Tea"})
	fmt.Println(wrongData)
	fmt.Println(errors.Unwrap(wrongData))

	// Output:
	// 200 <ul><li>Tea</li><li>Jam</li></ul>
	// unknown_template: template "orders" is not defined; did you mean "orders.html"?
	// execute_failed: template "orders.html" failed at orders.html:1:22 in "row"; unwrap this error for the reason
	// execute template: template: orders.html:1:22: executing "row" at <.Title>: can't evaluate field Title in type string
}
