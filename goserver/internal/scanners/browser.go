package scanners

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/playwright-community/playwright-go"
	"golang.org/x/net/html"
)

const systemChromiumPath = "/usr/bin/chromium"

// Scheduled and temporary scans share the same Chromium capacity.
var browserScrapeSlot = make(chan struct{}, 1)

// Full Playwright diagnostics include command lines and are useful in the
// server journal. Scanner errors also reach Discord, so keep those concise.
var browserDiagnosticLog = log.New(os.Stderr, "", log.LstdFlags)

type browserStartupError struct {
	stage string
	cause error
}

func (e browserStartupError) Error() string {
	message := e.cause.Error()
	if strings.Contains(message, "cannot track application process") {
		return e.stage + ": Ubuntu's Chromium snap could not track the browser process"
	}
	summary, _, _ := strings.Cut(message, "\n")
	return e.stage + ": " + summary
}

func (e browserStartupError) Unwrap() error { return e.cause }

func browserStartupFailure(stage string, cause error) error {
	browserDiagnosticLog.Printf("%s: %v", stage, cause)
	return browserStartupError{stage: stage, cause: cause}
}

// CleanSelectionText extracts text from a goquery.Selection and normalizes spacing between elements and words.
func CleanSelectionText(s *goquery.Selection) string {
	var parts []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			txt := strings.TrimSpace(n.Data)
			if txt != "" {
				parts = append(parts, txt)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range s.Nodes {
		walk(n)
	}
	raw := strings.Join(parts, " ")
	return strings.Join(strings.Fields(raw), " ")
}

// GetPageHTMLWithBrowser launches the best suited browser engine (headless or headed)
// depending on the target URL to bypass blocks, navigates to the URL, and returns the outer HTML.
func GetPageHTMLWithBrowser(ctx context.Context, targetUrl string, timeout time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case browserScrapeSlot <- struct{}{}:
		defer func() { <-browserScrapeSlot }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	pw, err := playwright.Run()
	if err != nil {
		return "", browserStartupFailure("failed to start Playwright", err)
	}
	defer pw.Stop()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	launchTimeout := browserTimeoutMillis(ctx, 30*time.Second)

	var browser playwright.Browser
	var userAgent string

	if strings.Contains(targetUrl, "ebay.com.au") || strings.Contains(targetUrl, "ebay.com") {
		browser, err = pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
			ExecutablePath: playwright.String(systemChromiumPath),
			Timeout:        playwright.Float(launchTimeout),
			Headless:       playwright.Bool(true),
			Args: []string{
				"--disable-blink-features=AutomationControlled",
				"--no-sandbox",
			},
		})
		userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.1 Safari/605.1.15"
	} else if strings.Contains(targetUrl, "gumtree.com.au") || strings.Contains(targetUrl, "gumtree.com") {
		// Gumtree requires headed Chromium to bypass anti-bot blocks
		// We launch it off-screen so it is completely invisible to the user
		browser, err = pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
			ExecutablePath: playwright.String(systemChromiumPath),
			Timeout:        playwright.Float(launchTimeout),
			Headless:       playwright.Bool(false),
			Args: []string{
				"--disable-blink-features=AutomationControlled",
				"--no-sandbox",
				"--window-position=-10000,-10000",
			},
		})
		userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36"
	} else {
		// Default to Chromium in headless mode (e.g. for Salvos)
		browser, err = pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
			ExecutablePath: playwright.String(systemChromiumPath),
			Timeout:        playwright.Float(launchTimeout),
			Headless:       playwright.Bool(true),
			Args: []string{
				"--disable-blink-features=AutomationControlled",
				"--no-sandbox",
			},
		})
		userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36"
	}

	if err != nil {
		return "", browserStartupFailure("failed to launch Chromium", err)
	}
	defer browser.Close()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	browserCtx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		UserAgent: playwright.String(userAgent),
		Viewport: &playwright.Size{
			Width:  1920,
			Height: 1080,
		},
		Locale: playwright.String("en-US"),
	})
	if err != nil {
		return "", fmt.Errorf("failed to create browser context: %w", err)
	}
	defer browserCtx.Close()

	page, err := browserCtx.NewPage()
	if err != nil {
		return "", fmt.Errorf("failed to open new page: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, err = page.Goto(targetUrl, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateLoad,
		Timeout:   playwright.Float(browserTimeoutMillis(ctx, timeout)),
	})
	if err != nil {
		return "", fmt.Errorf("failed to load page: %w", err)
	}

	// Sleep 3 seconds to let dynamic content render
	if !sleepWithContext(ctx, 3*time.Second) {
		return "", ctx.Err()
	}

	htmlContent, err := page.Content()
	if err != nil {
		return "", fmt.Errorf("failed to get page content: %w", err)
	}

	return htmlContent, nil
}

func scrapeUrlWithBrowser(ctx context.Context, url string) (*goquery.Document, error) {
	return scrapeUrlWithBrowserTimeout(ctx, url, 30*time.Second)
}

func scrapeUrlWithBrowserTimeout(ctx context.Context, url string, timeout time.Duration) (*goquery.Document, error) {
	htmlStr, err := GetPageHTMLWithBrowser(ctx, url, timeout)
	if err != nil {
		return nil, err
	}
	return goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
}

// Playwright interprets zero as no timeout. Round sub-millisecond budgets up.
func browserTimeoutMillis(ctx context.Context, limit time.Duration) float64 {
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline))
	}
	return float64(max(1, limit.Milliseconds()))
}

// CheckBrowser checks if Playwright driver can be initialized and Chromium launched.
// It automatically installs/verifies browser binaries when run.
func CheckBrowser(ctx context.Context) error {
	if err := playwright.Install(&playwright.RunOptions{SkipInstallBrowsers: true}); err != nil {
		return fmt.Errorf("failed to install playwright driver: %w", err)
	}

	pw, err := playwright.Run()
	if err != nil {
		return fmt.Errorf("failed to start playwright runtime: %w", err)
	}
	defer pw.Stop()

	// Launch the system Chromium binary in headless mode for checks.
	browser, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		ExecutablePath: playwright.String(systemChromiumPath),
		Headless:       playwright.Bool(true),
	})
	if err != nil {
		return fmt.Errorf("failed to launch chromium: %w", err)
	}
	browser.Close()
	return nil
}
