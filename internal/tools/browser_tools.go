package tools

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gwakko/agent-in-browser/internal/browser"
	"github.com/gwakko/agent-in-browser/internal/page"
	"github.com/gwakko/agent-in-browser/internal/session"
)

func init() {
	register(Tool{
		Name: "browser_status",
		Description: "Read-only health check: report which browser is connected (name, protocol CDP or BiDi, endpoint, and for launched browsers " +
			"the PID, headless flag and profile directory) and list the open tabs with the current one marked. Starts the browser first if none is " +
			"running, so it is a good first call in a session. Use tabs_list when you only need the tabs, browsers_installed to see what could be launched.",
		InputSchema: object(props{}),
		ReadOnly:    true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, "")
			if err != nil {
				return nil, err
			}
			in := s.Instance()
			var b strings.Builder
			fmt.Fprintf(&b, "Browser: %s (%s)\nEndpoint: %s\n", in.Browser, drv.Protocol(), in.Endpoint)
			if in.PID > 0 {
				fmt.Fprintf(&b, "PID: %d, headless: %v, profile: %s\n", in.PID, in.Headless, in.UserDataDir)
			}
			b.WriteString("\n")
			b.WriteString(renderTabs(ctx, drv, tab))
			return textResult("%s", b.String()), nil
		},
	})

	register(Tool{
		Name: "browsers_installed",
		Description: "Read-only: list the browsers installed on this machine (Chrome, Edge, Brave, Chromium, Vivaldi, Opera, Firefox, Safari), one per line " +
			"with name, protocol, executable path and whether agent-in-browser can drive it (Safari is detected but not yet supported). " +
			"Does not launch anything. Use the listed name as the browser option when starting the server; browser_status shows the one in use.",
		InputSchema: object(props{}),
		ReadOnly:    true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			var b strings.Builder
			for _, f := range browser.Installed() {
				status := "supported"
				if !f.Kind.Supported {
					status = "detected, not yet supported"
				}
				fmt.Fprintf(&b, "%-16s %-28s %-9s %s  [%s]\n", f.Kind.Name, f.Kind.Title, f.Kind.Protocol, f.Path, status)
			}
			if b.Len() == 0 {
				b.WriteString("No known browsers found.")
			}
			return textResult("%s", b.String()), nil
		},
	})

	register(Tool{
		Name: "tabs_list",
		Description: "Read-only: list the open tabs of the connected browser, one per line as tab id, title and URL, where * marks the current tab " +
			"(the default target of page tools). Use the ids with tab_select, tab_close or any tool's `tab` argument. Launches the browser if needed. " +
			"For browser details as well use browser_status.",
		InputSchema: object(props{}),
		ReadOnly:    true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, "")
			if err != nil {
				return nil, err
			}
			return textResult("%s", renderTabs(ctx, drv, tab)), nil
		},
	})

	register(Tool{
		Name: "tab_new",
		Description: "Open a new browser tab, optionally at a URL, and make it the current tab so later page tools act on it. " +
			"Waits for the page to load when a URL is given. Returns the new tab id, title and URL; use that id with tab_select, tab_close " +
			"or the `tab` argument of other tools. Use navigate instead to change the page of an existing tab.",
		InputSchema: object(props{"url": str("URL to open; scheme defaults to https://. Omit for a blank tab.")}),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, err := s.Driver(ctx)
			if err != nil {
				return nil, err
			}
			url := normalizeURL(a.Str("url"))
			id, err := drv.NewTab(ctx, url)
			if err != nil {
				return nil, err
			}
			s.SetCurrent(id)
			_ = drv.ActivateTab(ctx, id)
			if url != "" && url != "about:blank" {
				s.WaitReady(ctx, drv, id, 30*time.Second)
			}
			return pageInfo(ctx, s, drv, id, "Opened tab "+id)
		},
	})

	register(Tool{
		Name: "tab_select",
		Description: "Switch to an existing tab: brings it to the front and makes it the default target of all page tools. " +
			"Returns the tab's title and URL. Get ids from tabs_list or tab_new; an unknown id returns an error. " +
			"Does not reload or change the page. To act on a tab once without switching, pass `tab` to that tool instead.",
		InputSchema: object(props{"tab": str("Tab id from tabs_list, e.g. as printed in its first column.")}, "tab"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, err := s.Driver(ctx)
			if err != nil {
				return nil, err
			}
			id := a.Str("tab")
			if err := drv.ActivateTab(ctx, id); err != nil {
				return nil, err
			}
			s.SetCurrent(id)
			return pageInfo(ctx, s, drv, id, "Selected tab "+id)
		},
	})

	register(Tool{
		Name: "tab_close",
		Description: "Close one tab and discard its page state; the browser itself keeps running. Defaults to the current tab; " +
			"pass `tab` to close another. Returns the id of the tab that is current afterwards. " +
			"To shut down the whole browser use browser_close. Element refs from the closed tab are gone.",
		InputSchema: object(tabProp),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			if err := drv.CloseTab(ctx, tab); err != nil {
				return nil, err
			}
			time.Sleep(100 * time.Millisecond)
			_, cur, err := s.Tab(ctx, "")
			if err != nil {
				return nil, err
			}
			return textResult("Closed tab %s; current tab is now %s", tab, cur), nil
		},
	})

	register(Tool{
		Name: "navigate",
		Description: "Load a URL in a tab, or go back, forward or reload its history, then wait until the page has loaded (or timeout_ms passes, " +
			"reported as \"still loading\"). Returns the final title, URL and tab id. Give either url or action. Loading a URL clears the " +
			"tab's captured network requests. Element refs from earlier snapshots become invalid, so call snapshot next. " +
			"Use tab_new to open a page in a new tab and click on links to follow them.",
		InputSchema: object(with(tabProp, props{
			"url":        str("Destination URL; scheme defaults to https://, file:// and about: URLs are accepted."),
			"action":     enum("History action to run instead of loading a url.", "back", "forward", "reload"),
			"timeout_ms": intg("How long to wait for the page to finish loading, in milliseconds (default 30000)."),
		})),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			switch a.Str("action") {
			case "back":
				_, err = drv.Evaluate(ctx, tab, "history.back()")
			case "forward":
				_, err = drv.Evaluate(ctx, tab, "history.forward()")
			case "reload":
				_, err = drv.Evaluate(ctx, tab, "location.reload()")
			case "":
				url := normalizeURL(a.Str("url"))
				if url == "" {
					return nil, errors.New("url or action is required")
				}
				drv.ClearNetwork(tab)
				err = drv.Navigate(ctx, tab, url)
			default:
				return nil, fmt.Errorf("unknown action %q", a.Str("action"))
			}
			if err != nil {
				return nil, err
			}
			note := ""
			if !s.WaitReady(ctx, drv, tab, time.Duration(a.Int("timeout_ms", 30000))*time.Millisecond) {
				note = " (still loading)"
			}
			return pageInfo(ctx, s, drv, tab, "Navigated"+note)
		},
	})

	register(Tool{
		Name: "snapshot",
		Description: "Read-only: return a compact text outline of the page: headings, landmarks and every visible interactive element " +
			"(links, buttons, inputs, selects) with its role, accessible name, state and a ref such as [ref=e12]. It sees through shadow DOM " +
			"and same-origin iframes. Use the refs with click, hover, type, fill_form and scroll. Call it first on any page, and again after " +
			"navigation or large page changes, because refs go stale. Far cheaper than screenshot for understanding structure. " +
			"mode=all also includes text blocks; use get_text to just read content.",
		InputSchema: object(with(tabProp, props{
			"mode":      enum("interactive (default): headings and interactive elements only; all: also include text blocks.", "interactive", "all"),
			"selector":  str("CSS selector of a subtree to outline instead of the whole page, e.g. \"form\" or \"#checkout\"."),
			"max_chars": intg("Maximum characters of output (default 20000); narrow with selector for big pages."),
		})),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			var out string
			err = s.PageCall(ctx, drv, tab, &out, "snapshot", map[string]any{
				"mode": a.Str("mode"), "selector": a.Str("selector"), "maxChars": a.Int("max_chars", 20000),
			})
			if err != nil {
				return nil, err
			}
			return textResult("%s", out), nil
		},
	})

	register(Tool{
		Name: "find",
		Description: "Read-only: search the page for visible elements whose text, accessible label, placeholder, id or name contains the query " +
			"(case-insensitive) and return each with its role, name and a ref you can pass to click, type, hover or fill_form. " +
			"Use it to locate one element on a large page without a full snapshot. Returns nothing when no visible element matches; " +
			"try a shorter query or call snapshot.",
		InputSchema: object(with(tabProp, props{
			"query": str("Text to look for in element text, label, placeholder, id or name (case-insensitive substring)."),
			"limit": intg("Maximum number of matches to return (default 20)."),
		}), "query"),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			var out string
			if err := s.PageCall(ctx, drv, tab, &out, "find", a.Str("query"), a.Int("limit", 20)); err != nil {
				return nil, err
			}
			return textResult("%s", out), nil
		},
	})

	register(Tool{
		Name: "click",
		Description: "Click an element, chosen by ref, CSS selector or visible text, or a viewport point x,y, using real trusted mouse events " +
			"(so it works on links, buttons, custom widgets and checkboxes). The element is scrolled into view first. Returns what was clicked " +
			"(and warns if another element covers it); if the click navigated, it waits for the new page and reports its title and URL. " +
			"Refs may be stale after navigation, so snapshot again. Use hover to move without clicking, fill_form for form fields.",
		InputSchema: object(with(with(tabProp, targetProps), props{
			"x":      num("Viewport x coordinate in CSS px, used instead of an element."),
			"y":      num("Viewport y coordinate in CSS px."),
			"button": enum("Mouse button (default left).", "left", "right", "middle"),
			"double": boolean("Double-click instead of a single click (default false)."),
		})),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			x, y, desc, err := locate(ctx, s, drv, tab, a)
			if err != nil {
				return nil, err
			}
			count := 1
			if a.Bool("double", false) {
				count = 2
			}
			before, _ := drv.Evaluate(ctx, tab, "location.href")
			if err := drv.Click(ctx, tab, x, y, a.Str("button"), count); err != nil {
				return nil, err
			}
			msg := "Clicked " + desc
			time.Sleep(150 * time.Millisecond)
			if after, err := drv.Evaluate(ctx, tab, "location.href"); err != nil || after != before {
				s.WaitReady(ctx, drv, tab, 15*time.Second)
				msg += navigatedSuffix(ctx, drv, tab)
			}
			return textResult("%s", msg), nil
		},
	})

	register(Tool{
		Name: "hover",
		Description: "Move the real mouse pointer over an element or a viewport point without clicking, to open hover menus, " +
			"tooltips or lazy content. The element is scrolled into view and its centre is used. Returns what is being hovered " +
			"(and warns if another element covers it). Take a snapshot or screenshot afterwards to see what appeared. " +
			"Give one of ref, selector, match or x+y; use click to press instead.",
		InputSchema: object(with(with(tabProp, targetProps), props{"x": num("Viewport x in CSS px, used instead of an element."), "y": num("Viewport y in CSS px.")})),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			x, y, desc, err := locate(ctx, s, drv, tab, a)
			if err != nil {
				return nil, err
			}
			if err := drv.Hover(ctx, tab, x, y); err != nil {
				return nil, err
			}
			return textResult("Hovering %s", desc), nil
		},
	})

	register(Tool{
		Name: "type",
		Description: "Type text into an input, textarea or contenteditable using real keyboard input events. If an element is given (ref, selector or match) " +
			"it is focused and, by default, cleared first; otherwise the text goes to the element that already has focus. submit=true presses Enter " +
			"afterwards and, if that navigates, reports the new page. Returns the number of characters typed. " +
			"To set several fields, selects or checkboxes in one call use fill_form; for non-text keys such as Tab or Escape use press_key.",
		InputSchema: object(with(with(tabProp, targetProps), props{
			"text":   str("Text to type, inserted as typed input."),
			"clear":  boolean("Clear the field before typing (default true when an element is given; set false to append)."),
			"submit": boolean("Press Enter after typing, e.g. to submit a search box (default false)."),
		}), "text"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			desc := "focused element"
			if t := a.target(); len(t) > 0 {
				fn := "focus"
				if a.Bool("clear", true) {
					fn = "clear"
				}
				if err := s.PageCall(ctx, drv, tab, &desc, fn, t); err != nil {
					return nil, err
				}
			}
			if err := drv.InsertText(ctx, tab, a.Str("text")); err != nil {
				return nil, err
			}
			msg := fmt.Sprintf("Typed %d chars into %s", len([]rune(a.Str("text"))), desc)
			if a.Bool("submit", false) {
				c, _ := browser.ParseCombo("Enter")
				if err := drv.Press(ctx, tab, c); err != nil {
					return nil, err
				}
				time.Sleep(200 * time.Millisecond)
				s.WaitReady(ctx, drv, tab, 15*time.Second)
				msg += " and pressed Enter" + navigatedSuffix(ctx, drv, tab)
			}
			return textResult("%s", msg), nil
		},
	})

	register(Tool{
		Name: "press_key",
		Description: "Send a real key press (or combination) to whatever element currently has focus: submit with Enter, close dialogs " +
			"with Escape, move with Tab or the arrow keys, or use shortcuts such as Control+a, Control+c, Control+v. " +
			"Focus first with click or type if needed. To enter text use type instead; to set form fields use fill_form. " +
			"Returns the key and repeat count; page changes are not reported, so snapshot afterwards. " +
			"An unrecognised key name returns an error.",
		InputSchema: object(with(tabProp, props{
			"keys":   str("One key or a '+'-joined combo, e.g. Enter, Escape, Tab, ArrowDown, PageDown, a, Control+a, Meta+Shift+k. Modifiers: Control, Shift, Alt, Meta."),
			"repeat": intg("Times to press the key (default 1)."),
		}), "keys"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			c, err := browser.ParseCombo(a.Str("keys"))
			if err != nil {
				return nil, err
			}
			n := a.Int("repeat", 1)
			for i := 0; i < n; i++ {
				if err := drv.Press(ctx, tab, c); err != nil {
					return nil, err
				}
			}
			return textResult("Pressed %s x%d", a.Str("keys"), n), nil
		},
	})

	register(Tool{
		Name: "fill_form",
		Description: "Set the values of several form fields in one call: text inputs and textareas (string), selects (option value or visible label), " +
			"checkboxes and radios (true/false). Each field is located by ref, selector or visible label and scrolled into view; input and change events " +
			"are fired so React, Vue and Angular see the update. Returns one line per field with the value set, and stops with an error naming the " +
			"failing fields[i]. It does not submit the form: click the submit button afterwards. For typing key by key use type.",
		InputSchema: object(with(tabProp, props{
			"fields": map[string]any{
				"type":        "array",
				"description": "Fields to set, in order. Each needs a target (ref, selector or match) and a value.",
				"items": object(with(targetProps, props{
					"value": map[string]any{"description": "Value to set: a string or number for inputs and selects, true/false for checkboxes and radios.", "type": []string{"string", "number", "boolean"}},
				}), "value"),
			},
		}), "fields"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			fields, _ := a["fields"].([]any)
			if len(fields) == 0 {
				return nil, errors.New("fields must be a non-empty array")
			}
			var lines []string
			for i, f := range fields {
				m, ok := f.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("fields[%d] must be an object", i)
				}
				fa := Args(m)
				var desc string
				if err := s.PageCall(ctx, drv, tab, &desc, "setValue", fa.target(), m["value"]); err != nil {
					return nil, fmt.Errorf("fields[%d]: %w", i, err)
				}
				lines = append(lines, desc)
			}
			return textResult("Set %d fields:\n%s", len(lines), strings.Join(lines, "\n")), nil
		},
	})

	register(Tool{
		Name: "scroll",
		Description: "Scroll the page, or a scrollable container, by an amount in a direction; or scroll a given element (ref, selector or match) " +
			"into the centre of the view. Returns the new scroll position and the maximum scroll, so you can tell when you reached the end. " +
			"Use it for lazy-loaded or long pages; click and hover already scroll their target into view, so you rarely need it for those.",
		InputSchema: object(with(with(tabProp, targetProps), props{
			"direction": enum("Scroll direction (default down). Ignored when an element is given.", "up", "down", "left", "right"),
			"amount":    intg("Distance in CSS pixels (default 600)."),
			"within":    str("CSS selector of a scrollable container (e.g. a modal or list) to scroll instead of the window."),
		})),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			opts := a.target()
			amt := a.Int("amount", 600)
			switch a.Str("direction") {
			case "up":
				opts["dy"] = -amt
			case "left":
				opts["dx"] = -amt
			case "right":
				opts["dx"] = amt
			default:
				opts["dy"] = amt
			}
			if w := a.Str("within"); w != "" {
				opts["within"] = w
			}
			var out string
			if err := s.PageCall(ctx, drv, tab, &out, "scroll", opts); err != nil {
				return nil, err
			}
			return textResult("%s", out), nil
		},
	})

	register(Tool{
		Name: "wait_for",
		Description: "Read-only: pause until a condition holds, polling every 200 ms: given text appears in the page, a CSS selector becomes visible, or the URL " +
			"contains a substring; gone=true waits for the opposite. Returns how long it waited, or an error on timeout. Use it after clicks that load content " +
			"asynchronously instead of guessing delays. With only ms it just sleeps (up to 60000). Give exactly one of text, selector or url.",
		InputSchema: object(with(tabProp, props{
			"text":       str("Text that should appear somewhere in the page body."),
			"selector":   str("CSS selector of an element that should become visible."),
			"url":        str("Substring the tab URL should contain."),
			"gone":       boolean("Wait for the condition to become false instead, e.g. for a spinner to disappear."),
			"ms":         intg("Plain sleep in milliseconds (max 60000); only used when no text, selector or url is given."),
			"timeout_ms": intg("Give up and return an error after this many milliseconds (default 10000)."),
		})),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			cond := map[string]any{"text": a.Str("text"), "selector": a.Str("selector"), "url": a.Str("url"), "gone": a.Bool("gone", false)}
			if a.Str("text") == "" && a.Str("selector") == "" && a.Str("url") == "" {
				ms := min(a.Int("ms", 1000), 60000)
				time.Sleep(time.Duration(ms) * time.Millisecond)
				return textResult("Waited %dms", ms), nil
			}
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			timeout := time.Duration(a.Int("timeout_ms", 10000)) * time.Millisecond
			start := time.Now()
			for {
				var ok bool
				if err := s.PageCall(ctx, drv, tab, &ok, "check", cond); err == nil && ok {
					return textResult("Condition met after %dms", time.Since(start).Milliseconds()), nil
				}
				if time.Since(start) > timeout {
					return nil, fmt.Errorf("timed out after %s waiting for %v", timeout, describeCond(cond))
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(200 * time.Millisecond):
				}
			}
		},
	})

	register(Tool{
		Name: "get_text",
		Description: "Read-only: return the visible text of the page, or of the first element matching a CSS selector, as plain text. " +
			"Best for reading articles, search results, table contents and status messages; the text is prefixed with the page title and URL. It carries no element refs: " +
			"use snapshot when you need to click or type, and screenshot for visual layout. Hidden text is excluded. " +
			"Output is cut at max_chars; narrow with a selector for long pages.",
		InputSchema: object(with(tabProp, props{
			"selector":  str("CSS selector of the region to read (default: the whole body)."),
			"max_chars": intg("Maximum characters to return (default 30000)."),
		})),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			var out string
			if err := s.PageCall(ctx, drv, tab, &out, "text", a.Str("selector"), a.Int("max_chars", 30000)); err != nil {
				return nil, err
			}
			return textResult("%s", out), nil
		},
	})

	register(Tool{
		Name: "screenshot",
		Description: "Read-only: capture the visible viewport of a tab as a PNG image returned to you (full-page capture is not supported: scroll and capture " +
			"again). Use it to check visual layout, colours or images, since snapshot and get_text only describe structure and text. Pass path to also " +
			"save the file, creating folders as needed; the result then includes the saved path. Size follows the viewport set by resize.",
		InputSchema: object(with(tabProp, props{"path": str("File path to also save the PNG to, e.g. out/page.png (parent folders are created). Omit to only return the image.")})),
		ReadOnly:    true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			png, err := drv.Screenshot(ctx, tab)
			if err != nil {
				return nil, err
			}
			res := &Result{Content: []Content{{Type: "image", MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(png)}}}
			if p := a.Str("path"); p != "" {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(p, png, 0o644); err != nil {
					return nil, err
				}
				res.Content = append(res.Content, Content{Type: "text", Text: "Saved screenshot to " + p})
			}
			return res, nil
		},
	})

	register(Tool{
		Name: "evaluate",
		Description: "Run JavaScript inside the page and return the result as JSON text. A bare expression is returned as is (document.title); " +
			"code with several statements needs an explicit `return`. Promises are awaited. Output is truncated after 50000 characters. " +
			"Use for data the other tools cannot read (computed styles, storage, app state) and for custom checks; prefer click, type and fill_form " +
			"for interaction, since they send real input events. Side effects on the page are real.",
		InputSchema: object(with(tabProp, props{"code": str("JavaScript: a single expression, or a function body that uses `return`, e.g. \"return [...document.links].length\".")}), "code"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			out, err := drv.Evaluate(ctx, tab, page.UserCode(a.Str("code")))
			if err != nil {
				return nil, err
			}
			if len(out) > 50000 {
				out = out[:50000] + "… [truncated]"
			}
			return textResult("%s", out), nil
		},
	})

	register(Tool{
		Name: "console_messages",
		Description: "Read-only: list browser console output (console.log/warn/error and uncaught exceptions) captured since " +
			"agent-in-browser attached to the tab, one line per entry as `[time] LEVEL text`, oldest first. " +
			"Use it to debug a page after an action fails or to confirm no errors. Capture starts on attach, so messages printed " +
			"during an earlier page load are missed: navigate with action=reload first. Use `clear` to reset between steps. " +
			"For HTTP traffic use network_requests.",
		InputSchema: object(with(tabProp, props{
			"level":   enum("Only entries of this level (error also includes uncaught exceptions).", "error", "warn", "info", "log", "debug"),
			"pattern": str("Regular expression the message text must match."),
			"limit":   intg("Return only the last N matching entries (default 100)."),
			"clear":   boolean("Empty the console buffer after reading so the next call only shows new messages."),
		})),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			re, err := compileOpt(a.Str("pattern"))
			if err != nil {
				return nil, err
			}
			var lines []string
			for _, e := range drv.Console(tab) {
				if lv := a.Str("level"); lv != "" && e.Level != lv {
					continue
				}
				if re != nil && !re.MatchString(e.Text) {
					continue
				}
				lines = append(lines, fmt.Sprintf("[%s] %s %s", e.Time.Format("15:04:05.000"), strings.ToUpper(e.Level), e.Text))
			}
			lines = lastN(lines, a.Int("limit", 100))
			if a.Bool("clear", false) {
				drv.ClearConsole(tab)
			}
			if len(lines) == 0 {
				return textResult("No console messages captured (capture starts when agent-in-browser attaches to the tab; reload to catch load-time messages)."), nil
			}
			return textResult("%s", strings.Join(lines, "\n")), nil
		},
	})

	register(Tool{
		Name: "network_requests",
		Description: "Read-only: list network requests made by the tab since agent-in-browser attached, one line per request with " +
			"method, HTTP status (or FAILED reason / pending), resource type and URL. Use it to check that an API call fired, " +
			"find 4xx/5xx errors or see what a page loads. Request and response bodies are not included. Requests made before " +
			"attaching are missed, so navigate with action=reload first. For script errors use console_messages.",
		InputSchema: object(with(tabProp, props{
			"pattern":     str("Regular expression the request URL must match, e.g. \"/api/\"."),
			"failed_only": boolean("Only network failures and responses with HTTP status 400 or above."),
			"limit":       intg("Return only the last N matching requests (default 100)."),
			"clear":       boolean("Empty the request buffer after reading so the next call only shows new requests."),
		})),
		ReadOnly: true,
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			re, err := compileOpt(a.Str("pattern"))
			if err != nil {
				return nil, err
			}
			var lines []string
			for _, e := range drv.Network(tab) {
				if re != nil && !re.MatchString(e.URL) {
					continue
				}
				if a.Bool("failed_only", false) && e.Failed == "" && e.Status < 400 {
					continue
				}
				status := fmt.Sprint(e.Status)
				switch {
				case e.Failed != "":
					status = "FAILED " + e.Failed
				case e.Status == 0:
					status = "pending"
				}
				lines = append(lines, fmt.Sprintf("%-6s %-24s %s %s", e.Method, status, e.Type, e.URL))
			}
			lines = lastN(lines, a.Int("limit", 100))
			if a.Bool("clear", false) {
				drv.ClearNetwork(tab)
			}
			if len(lines) == 0 {
				return textResult("No requests captured (capture starts when agent-in-browser attaches to the tab)."), nil
			}
			return textResult("%s", strings.Join(lines, "\n")), nil
		},
	})

	register(Tool{
		Name: "resize",
		Description: "Set the tab's viewport to a given size in CSS pixels, to test responsive layouts (e.g. 390x844 phone, " +
			"768x1024 tablet, 1440x900 desktop). It emulates the size inside the page and does not move or resize the browser window. " +
			"Applies to this tab until the browser is closed or you resize again; reload may be needed for layouts that read the size on load. " +
			"Returns the size set; width and height must be positive. Screenshots afterwards use the new size.",
		InputSchema: object(with(tabProp, props{"width": intg("Viewport width in CSS px, e.g. 390."), "height": intg("Viewport height in CSS px, e.g. 844.")}), "width", "height"),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			drv, tab, err := s.Tab(ctx, a.Str("tab"))
			if err != nil {
				return nil, err
			}
			w, h := a.Int("width", 0), a.Int("height", 0)
			if w <= 0 || h <= 0 {
				return nil, errors.New("width and height must be positive")
			}
			if err := drv.SetViewport(ctx, tab, w, h); err != nil {
				return nil, err
			}
			return textResult("Viewport set to %dx%d", w, h), nil
		},
	})

	register(Tool{
		Name: "browser_close",
		Description: "Shut down the browser agent-in-browser is driving, closing all its tabs and discarding in-memory page state; the profile on disk " +
			"(cookies, logins) is kept. This also closes a browser you attached to with an endpoint. The next tool call starts a fresh browser automatically. " +
			"Use it to finish a session or recover from a stuck browser; to close one page use tab_close.",
		InputSchema: object(props{}),
		run: func(ctx context.Context, s *session.Session, a Args) (*Result, error) {
			if err := s.Stop(ctx); err != nil {
				return nil, err
			}
			return textResult("Browser closed."), nil
		},
	})
}

// --- helpers ------------------------------------------------------------------

func locate(ctx context.Context, s *session.Session, drv browser.Driver, tab string, a Args) (x, y float64, desc string, err error) {
	if t := a.target(); len(t) > 0 {
		var p struct {
			X, Y          float64
			Width, Height float64
			Desc, Ref     string
			Covered       string
		}
		if err := s.PageCall(ctx, drv, tab, &p, "point", t); err != nil {
			return 0, 0, "", err
		}
		if p.Width == 0 && p.Height == 0 {
			return 0, 0, "", fmt.Errorf("%s has no size (hidden?)", p.Desc)
		}
		desc = fmt.Sprintf("%s [ref=%s]", p.Desc, p.Ref)
		if p.Covered != "" {
			desc += " (note: covered by " + p.Covered + " — the click may hit it)"
		}
		return p.X, p.Y, desc, nil
	}
	px, okx := a.Float("x")
	py, oky := a.Float("y")
	if !okx || !oky {
		return 0, 0, "", errors.New("give ref, selector, match, or x and y")
	}
	return px, py, fmt.Sprintf("at (%.0f, %.0f)", px, py), nil
}

func pageInfo(ctx context.Context, s *session.Session, drv browser.Driver, tab, prefix string) (*Result, error) {
	var info struct{ Title, URL string }
	err := s.Eval(ctx, drv, tab, page.Wrap("return {title: document.title, url: location.href};"), &info)
	if err != nil {
		return textResult("%s", prefix), nil
	}
	return textResult("%s\nTitle: %s\nURL: %s\nTab: %s", prefix, info.Title, info.URL, tab), nil
}

func navigatedSuffix(ctx context.Context, drv browser.Driver, tab string) string {
	url, err := drv.Evaluate(ctx, tab, "location.href")
	if err != nil {
		return ""
	}
	title, _ := drv.Evaluate(ctx, tab, "document.title")
	return fmt.Sprintf("; page is now %q (%s)", title, url)
}

func renderTabs(ctx context.Context, drv browser.Driver, current string) string {
	tabs, err := drv.Tabs(ctx)
	if err != nil {
		return "tabs: " + err.Error()
	}
	var b strings.Builder
	for _, t := range tabs {
		mark := " "
		if t.ID == current {
			mark = "*"
		}
		fmt.Fprintf(&b, "%s %s  %q  %s\n", mark, t.ID, t.Title, t.URL)
	}
	return b.String()
}

func normalizeURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || strings.Contains(u, "://") || strings.HasPrefix(u, "about:") || strings.HasPrefix(u, "data:") ||
		strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "javascript:") || strings.HasPrefix(u, "chrome:") {
		return u
	}
	if strings.HasPrefix(u, "localhost") || strings.HasPrefix(u, "127.0.0.1") || strings.HasPrefix(u, "0.0.0.0") {
		return "http://" + u
	}
	return "https://" + u
}

func compileOpt(p string) (*regexp.Regexp, error) {
	if p == "" {
		return nil, nil
	}
	re, err := regexp.Compile("(?i)" + p)
	if err != nil {
		return nil, fmt.Errorf("bad pattern: %w", err)
	}
	return re, nil
}

func lastN(s []string, n int) []string {
	if n > 0 && len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func describeCond(c map[string]any) string {
	var parts []string
	for _, k := range []string{"text", "selector", "url"} {
		if v, _ := c[k].(string); v != "" {
			parts = append(parts, fmt.Sprintf("%s=%q", k, v))
		}
	}
	if g, _ := c["gone"].(bool); g {
		parts = append(parts, "gone")
	}
	return strings.Join(parts, " ")
}
