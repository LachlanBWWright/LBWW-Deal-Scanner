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

// Reusing a warm Playwright + Chromium instance across scrapes avoids the
// multi-second cold start of Ubuntu's Chromium snap on every URL. Access is
// serialized by browserScrapeSlot.
type reusableBrowserSession struct {
	pw       *playwright.Playwright
	browser  playwright.Browser
	headless bool
}

var sharedBrowser *reusableBrowserSession

type browserSiteProfile struct {
	headless      bool
	userAgent     string
	readySelector string
	blockAssets   bool
	extraArgs     []string
}

func browserProfileForURL(targetUrl string) browserSiteProfile {
	if strings.Contains(targetUrl, "ebay.com.au") || strings.Contains(targetUrl, "ebay.com") {
		return browserSiteProfile{
			headless:      true,
			userAgent:     "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.1 Safari/605.1.15",
			readySelector: "li.s-item, li.s-card",
			blockAssets:   true,
		}
	}
	if strings.Contains(targetUrl, "gumtree.com.au") || strings.Contains(targetUrl, "gumtree.com") {
		// Gumtree requires headed Chromium to bypass anti-bot blocks; position it off-screen.
		return browserSiteProfile{
			headless:      false,
			userAgent:     "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36",
			readySelector: "a[class*='user-ad-row-new-design'], a[href*='/s-ad/']",
			blockAssets:   false,
			extraArgs:     []string{"--window-position=-10000,-10000"},
		}
	}
	if strings.Contains(targetUrl, "salvosstores.com.au") {
		return browserSiteProfile{
			headless:      true,
			userAgent:     "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36",
			readySelector: "a[class*='line-clamp-3'], [class*='shadow-card']",
			blockAssets:   true,
		}
	}
	return browserSiteProfile{
		headless:  true,
		userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.0.0 Safari/537.36",
	}
}

func resetSharedBrowser() {
	if sharedBrowser == nil {
		return
	}
	if sharedBrowser.browser != nil {
		_ = sharedBrowser.browser.Close()
	}
	if sharedBrowser.pw != nil {
		_ = sharedBrowser.pw.Stop()
	}
	sharedBrowser = nil
}

func acquireSharedBrowser(ctx context.Context, profile browserSiteProfile) (playwright.Browser, error) {
	if sharedBrowser != nil && sharedBrowser.headless == profile.headless && sharedBrowser.browser != nil && sharedBrowser.browser.IsConnected() {
		return sharedBrowser.browser, nil
	}
	resetSharedBrowser()

	pw, err := playwright.Run()
	if err != nil {
		return nil, browserStartupFailure("failed to start Playwright", err)
	}
	if err := ctx.Err(); err != nil {
		_ = pw.Stop()
		return nil, err
	}

	args := append([]string{
		"--disable-blink-features=AutomationControlled",
		"--no-sandbox",
	}, profile.extraArgs...)

	launchTimeout := browserTimeoutMillis(ctx, 30*time.Second)
	browser, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		ExecutablePath: playwright.String(systemChromiumPath),
		Timeout:        playwright.Float(launchTimeout),
		Headless:       playwright.Bool(profile.headless),
		Args:           args,
	})
	if err != nil {
		_ = pw.Stop()
		return nil, browserStartupFailure("failed to launch Chromium", err)
	}

	sharedBrowser = &reusableBrowserSession{
		pw:       pw,
		browser:  browser,
		headless: profile.headless,
	}
	return browser, nil
}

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

	profile := browserProfileForURL(targetUrl)
	browser, err := acquireSharedBrowser(ctx, profile)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	browserCtx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		UserAgent: playwright.String(profile.userAgent),
		Viewport: &playwright.Size{
			Width:  1920,
			Height: 1080,
		},
		Locale: playwright.String("en-US"),
	})
	if err != nil {
		// Cached browser may have died between calls; relaunch once cleanly.
		resetSharedBrowser()
		browser, err = acquireSharedBrowser(ctx, profile)
		if err != nil {
			return "", err
		}
		browserCtx, err = browser.NewContext(playwright.BrowserNewContextOptions{
			UserAgent: playwright.String(profile.userAgent),
			Viewport: &playwright.Size{
				Width:  1920,
				Height: 1080,
			},
			Locale: playwright.String("en-US"),
		})
		if err != nil {
			return "", fmt.Errorf("failed to create browser context: %w", err)
		}
	}
	defer browserCtx.Close()

	page, err := browserCtx.NewPage()
	if err != nil {
		return "", fmt.Errorf("failed to open new page: %w", err)
	}
	if profile.blockAssets {
		_ = page.Route("**/*", func(route playwright.Route) {
			switch route.Request().ResourceType() {
			case "image", "media", "font", "stylesheet":
				_ = route.Abort()
			default:
				_ = route.Continue()
			}
		})
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, err = page.Goto(targetUrl, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		Timeout:   playwright.Float(browserTimeoutMillis(ctx, timeout)),
	})
	if err != nil {
		return "", fmt.Errorf("failed to load page: %w", err)
	}

	if profile.readySelector != "" {
		waitMs := browserTimeoutMillis(ctx, min(timeout, 4*time.Second))
		_, _ = page.WaitForSelector(profile.readySelector, playwright.PageWaitForSelectorOptions{
			State:   playwright.WaitForSelectorStateAttached,
			Timeout: playwright.Float(waitMs),
		})
	} else if !sleepWithContext(ctx, 1500*time.Millisecond) {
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
