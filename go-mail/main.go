package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

const version = "0.0.1"

// SMTP Provider
type Provider struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Security string `yaml:"security"`
}

type ProviderConfig struct {
	Providers map[string]Provider `yaml:"providers"`
}

type StringList []string

func (s *StringList) String() string {
	return strings.Join(*s, ",")
}

func (s *StringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// Command options
type Options struct {
	Provider     string
	ProviderFile string

	SMTPHost     string
	SMTPPort     int
	SMTPSecurity string

	Username      string
	Password      string
	PasswordStdin bool

	To      StringList
	Cc      StringList
	Bcc     StringList
	ReplyTo StringList

	From     string
	FromName string
	Subject  string

	Body     string
	BodyFile string
	TextFile string
	HTMLFile string

	Attachments StringList
	Headers     StringList

	Priority string
	Timeout  time.Duration
	Verbose  bool
	Quiet    bool
	DryRun   bool
}

// Built-in SMTP providers
var builtinProviders = map[string]Provider{
	"163":       {Host: "smtp.163.com", Port: 465, Security: "ssl"},
	"126":       {Host: "smtp.126.com", Port: 465, Security: "ssl"},
	"qq":        {Host: "smtp.qq.com", Port: 465, Security: "ssl"},
	"yeah":      {Host: "smtp.yeah.net", Port: 465, Security: "ssl"},
	"139":       {Host: "smtp.139.com", Port: 465, Security: "ssl"},
	"sina":      {Host: "smtp.sina.com", Port: 465, Security: "ssl"},
	"sohu":      {Host: "smtp.sohu.com", Port: 465, Security: "ssl"},
	"gmail":     {Host: "smtp.gmail.com", Port: 465, Security: "ssl"},
	"outlook":   {Host: "smtp-mail.outlook.com", Port: 587, Security: "starttls"},
	"hotmail":   {Host: "smtp-mail.outlook.com", Port: 587, Security: "starttls"},
	"office365": {Host: "smtp.office365.com", Port: 587, Security: "starttls"},
	"yahoo":     {Host: "smtp.mail.yahoo.com", Port: 465, Security: "ssl"},
	"icloud":    {Host: "smtp.mail.me.com", Port: 587, Security: "starttls"},
	"aliyun":    {Host: "smtp.aliyun.com", Port: 465, Security: "ssl"},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		printUsage()
		return nil
	}

	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println("gomail", version)
		return nil

	case "help", "--help", "-h", "-help":
		printUsage()
		return nil

	case "providers":
		listProviders()
		return nil

	case "send":
		return runSend(os.Args[2:])

	default:
		return fmt.Errorf("unknown command: %s", os.Args[1])
	}
}

const usage = `go-mail - SMTP command line mail sender

Usage:
  go-mail send [options]
  go-mail providers
  go-mail version

Commands:
  send       Send an email
  providers  List SMTP providers
  version    Show version

Use "go-mail send -h" for send options.
`

func printUsage() {
	fmt.Print(usage)
}

func listProviders() {
	fmt.Printf("%-12s %-32s %-8s %s\n",
		"NAME", "HOST", "PORT", "SECURITY")

	for name, p := range builtinProviders {
		fmt.Printf("%-12s %-32s %-8d %s\n",
			name, p.Host, p.Port, p.Security)
	}
}

// CLI
func runSend(args []string) error {
	var opts Options

	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	fs.StringVar(&opts.Provider, "provider", "", "SMTP provider")
	fs.StringVar(&opts.ProviderFile, "provider-file", "", "Provider YAML file")

	fs.StringVar(&opts.SMTPHost, "smtp-host", "", "SMTP server")
	fs.IntVar(&opts.SMTPPort, "smtp-port", 0, "SMTP port")
	fs.StringVar(&opts.SMTPSecurity, "smtp-security", "", "ssl, starttls, none")

	fs.StringVar(&opts.Username, "username", "", "SMTP username")
	fs.StringVar(&opts.Password, "password", "", "SMTP password")
	fs.BoolVar(&opts.PasswordStdin, "password-stdin", false, "Read password from stdin")

	fs.Var(&opts.To, "to", "Recipient (repeatable)")
	fs.Var(&opts.Cc, "cc", "CC recipient")
	fs.Var(&opts.Bcc, "bcc", "BCC recipient")
	fs.Var(&opts.ReplyTo, "reply-to", "Reply-To address")

	fs.StringVar(&opts.From, "from", "", "Sender address")
	fs.StringVar(&opts.FromName, "from-name", "", "Sender display name")
	fs.StringVar(&opts.Subject, "subject", "", "Email subject")

	fs.StringVar(&opts.Body, "body", "", "Plain text body")
	fs.StringVar(&opts.BodyFile, "body-file", "", "Body file (- for stdin)")
	fs.StringVar(&opts.TextFile, "text-file", "", "Plain text file")
	fs.StringVar(&opts.HTMLFile, "html-file", "", "HTML file")

	fs.Var(&opts.Attachments, "attach", "Attachment (repeatable)")
	fs.Var(&opts.Headers, "header", "Custom header: Key: Value")

	fs.StringVar(&opts.Priority, "priority", "", "high, normal, low")
	fs.DurationVar(&opts.Timeout, "timeout", 30*time.Second, "SMTP timeout")

	fs.BoolVar(&opts.Verbose, "verbose", false, "Verbose output")
	fs.BoolVar(&opts.Quiet, "quiet", false, "Quiet mode")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "Build without sending")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	if err := prepareOptions(&opts); err != nil {
		return err
	}

	if err := validateOptions(&opts); err != nil {
		return err
	}

	message, envelope, err := BuildMessage(&opts)
	if err != nil {
		return err
	}

	if opts.DryRun {
		fmt.Printf("Message built successfully (%d bytes)\n", len(message))
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := SendMail(ctx, &opts, message, envelope); err != nil {
		return err
	}

	if !opts.Quiet {
		fmt.Printf("Email sent successfully to %s\n",
			strings.Join(envelope, ", "))
	}

	return nil
}

// Resolve SMTP provider and password
func prepareOptions(opts *Options) error {
	providers := make(map[string]Provider)

	for name, provider := range builtinProviders {
		providers[name] = provider
	}

	if opts.ProviderFile != "" {
		data, err := os.ReadFile(opts.ProviderFile)
		if err != nil {
			return fmt.Errorf("read provider file: %w", err)
		}

		var cfg ProviderConfig
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return fmt.Errorf("parse provider file: %w", err)
		}

		for name, provider := range cfg.Providers {
			providers[strings.ToLower(name)] = provider
		}
	}

	if opts.Provider != "" {
		provider, ok := providers[strings.ToLower(opts.Provider)]
		if !ok {
			return fmt.Errorf("unknown SMTP provider: %s", opts.Provider)
		}

		if opts.SMTPHost == "" {
			opts.SMTPHost = provider.Host
		}
		if opts.SMTPPort == 0 {
			opts.SMTPPort = provider.Port
		}
		if opts.SMTPSecurity == "" {
			opts.SMTPSecurity = provider.Security
		}
	}

	opts.SMTPSecurity = strings.ToLower(opts.SMTPSecurity)

	if opts.SMTPPort == 0 {
		switch opts.SMTPSecurity {
		case "ssl":
			opts.SMTPPort = 465
		case "starttls":
			opts.SMTPPort = 587
		case "none":
			opts.SMTPPort = 25
		}
	}

	if opts.PasswordStdin {
		if opts.Password != "" {
			return errors.New("--password and --password-stdin cannot be used together")
		}

		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("read password: %w", err)
		}

		opts.Password = strings.TrimRight(string(data), "\r\n")
	} else if opts.Password == "" {
		opts.Password = os.Getenv("GOMAIL_PASSWORD")
	}

	if opts.From == "" {
		opts.From = opts.Username
	}

	return nil
}

func validateOptions(opts *Options) error {
	if opts.SMTPHost == "" {
		return errors.New("SMTP host is required")
	}

	if opts.SMTPPort < 1 || opts.SMTPPort > 65535 {
		return errors.New("invalid SMTP port")
	}

	switch opts.SMTPSecurity {
	case "ssl", "starttls", "none":
	default:
		return errors.New("SMTP security must be ssl, starttls or none")
	}

	if opts.Username == "" {
		return errors.New("SMTP username is required")
	}

	if opts.Password == "" {
		return errors.New("SMTP password is required")
	}

	if len(opts.To)+len(opts.Cc)+len(opts.Bcc) == 0 {
		return errors.New("at least one recipient is required")
	}

	if opts.Subject == "" {
		return errors.New("email subject is required")
	}

	if opts.Body != "" && opts.BodyFile != "" {
		return errors.New("--body and --body-file cannot be used together")
	}

	if opts.Body != "" && opts.TextFile != "" {
		return errors.New("--body and --text-file cannot be used together")
	}

	if opts.BodyFile != "" && opts.TextFile != "" {
		return errors.New("--body-file and --text-file cannot be used together")
	}

	if opts.Timeout <= 0 {
		return errors.New("timeout must be greater than zero")
	}

	if opts.Priority != "" {
		switch strings.ToLower(opts.Priority) {
		case "high", "normal", "low":
		default:
			return errors.New("priority must be high, normal or low")
		}
	}

	return nil
}

// Parse email addresses
func parseAddresses(values []string) ([]*mail.Address, error) {
	var result []*mail.Address

	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		addresses, err := mail.ParseAddressList(value)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", value, err)
		}

		result = append(result, addresses...)
	}

	return result, nil
}

func formatAddresses(addresses []*mail.Address) string {
	var values []string

	for _, address := range addresses {
		values = append(values, address.String())
	}

	return strings.Join(values, ", ")
}

func readFileOrStdin(path string) (string, error) {
	var data []byte
	var err error

	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}

	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}

	return string(data), nil
}

func readContent(body, bodyFile, textFile string) (string, error) {
	if bodyFile != "" {
		return readFileOrStdin(bodyFile)
	}

	if textFile != "" {
		return readFileOrStdin(textFile)
	}

	return body, nil
}

// MIME message builder
func BuildMessage(opts *Options) ([]byte, []string, error) {
	from, err := mail.ParseAddress(opts.From)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid sender: %w", err)
	}

	to, err := parseAddresses(opts.To)
	if err != nil {
		return nil, nil, err
	}

	cc, err := parseAddresses(opts.Cc)
	if err != nil {
		return nil, nil, err
	}

	bcc, err := parseAddresses(opts.Bcc)
	if err != nil {
		return nil, nil, err
	}

	replyTo, err := parseAddresses(opts.ReplyTo)
	if err != nil {
		return nil, nil, err
	}

	textBody, err := readContent(opts.Body, opts.BodyFile, opts.TextFile)
	if err != nil {
		return nil, nil, err
	}

	var htmlBody string
	if opts.HTMLFile != "" {
		htmlBody, err = readFileOrStdin(opts.HTMLFile)
		if err != nil {
			return nil, nil, err
		}
	}

	if textBody == "" && htmlBody == "" {
		return nil, nil, errors.New("email body is empty")
	}

	var envelope []string

	for _, address := range append(append(to, cc...), bcc...) {
		envelope = append(envelope, address.Address)
	}

	var buf bytes.Buffer

	writeHeader := func(key, value string) error {
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("invalid newline in header %s", key)
		}

		_, err := fmt.Fprintf(&buf, "%s: %s\r\n", key, value)
		return err
	}

	fromName := opts.FromName
	if fromName == "" {
		fromName = from.Name
	}

	fromHeader := (&mail.Address{
		Name:    fromName,
		Address: from.Address,
	}).String()

	if err := writeHeader("From", fromHeader); err != nil {
		return nil, nil, err
	}

	if len(to) > 0 {
		if err := writeHeader("To", formatAddresses(to)); err != nil {
			return nil, nil, err
		}
	}

	if len(cc) > 0 {
		if err := writeHeader("Cc", formatAddresses(cc)); err != nil {
			return nil, nil, err
		}
	}

	// Bcc must not appear in message headers.

	if len(replyTo) > 0 {
		if err := writeHeader("Reply-To", formatAddresses(replyTo)); err != nil {
			return nil, nil, err
		}
	}

	if err := writeHeader(
		"Subject",
		mime.QEncoding.Encode("UTF-8", opts.Subject),
	); err != nil {
		return nil, nil, err
	}

	if err := writeHeader("MIME-Version", "1.0"); err != nil {
		return nil, nil, err
	}

	if err := writeHeader("Date", time.Now().Format(time.RFC1123Z)); err != nil {
		return nil, nil, err
	}

	if opts.Priority != "" {
		priority := map[string]string{
			"high":   "1",
			"normal": "3",
			"low":    "5",
		}[strings.ToLower(opts.Priority)]

		if err := writeHeader("X-Priority", priority); err != nil {
			return nil, nil, err
		}
	}

	for _, header := range opts.Headers {
		key, value, ok := strings.Cut(header, ":")
		if !ok {
			return nil, nil, fmt.Errorf("invalid custom header: %s", header)
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)

		if !validHeaderName(key) {
			return nil, nil, fmt.Errorf("invalid header name: %s", key)
		}

		if err := writeHeader(key, value); err != nil {
			return nil, nil, err
		}
	}

	attachments, err := loadAttachments(opts.Attachments)
	if err != nil {
		return nil, nil, err
	}

	var content bytes.Buffer
	var contentType string
	var transferEncoding string

	switch {
	case len(attachments) > 0:
		boundary := randomBoundary()
		contentType = "multipart/mixed; boundary=" + boundary

		if textBody != "" && htmlBody != "" {
			alternativeBoundary := randomBoundary()

			fmt.Fprintf(
				&content,
				"--%s\r\nContent-Type: multipart/alternative; boundary=%s\r\n\r\n",
				boundary,
				alternativeBoundary,
			)

			writeAlternative(
				&content,
				alternativeBoundary,
				textBody,
				htmlBody,
			)
		} else {
			content.WriteString("--" + boundary + "\r\n")

			if htmlBody != "" {
				writeTextPart(&content, "text/html", htmlBody)
			} else {
				writeTextPart(&content, "text/plain", textBody)
			}
		}

		for _, attachment := range attachments {
			writeAttachment(&content, boundary, attachment)
		}

		fmt.Fprintf(&content, "--%s--\r\n", boundary)

	case textBody != "" && htmlBody != "":
		boundary := randomBoundary()
		contentType = "multipart/alternative; boundary=" + boundary

		writeAlternative(&content, boundary, textBody, htmlBody)

	case htmlBody != "":
		contentType = "text/html; charset=UTF-8"
		transferEncoding = "base64"
		writeEncodedText(&content, htmlBody)

	default:
		contentType = "text/plain; charset=UTF-8"
		transferEncoding = "base64"
		writeEncodedText(&content, textBody)
	}

	if err := writeHeader("Content-Type", contentType); err != nil {
		return nil, nil, err
	}

	// Important: CTE belongs to the MIME headers, not the body.
	if transferEncoding != "" {
		if err := writeHeader("Content-Transfer-Encoding", transferEncoding); err != nil {
			return nil, nil, err
		}
	}

	buf.WriteString("\r\n")
	buf.Write(content.Bytes())

	return buf.Bytes(), envelope, nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}

	for _, r := range name {
		if !((r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}

	return true
}

func randomBoundary() string {
	var data [18]byte

	if _, err := rand.Read(data[:]); err != nil {
		return fmt.Sprintf("gomail-%d", time.Now().UnixNano())
	}

	return "gomail-" + base64.RawURLEncoding.EncodeToString(data[:])
}

// Encode text body using Base64.
// This function writes BODY ONLY, not MIME headers.
func writeEncodedText(buf *bytes.Buffer, value string) {
	encoded := base64.StdEncoding.EncodeToString([]byte(value))

	for len(encoded) > 76 {
		buf.WriteString(encoded[:76])
		buf.WriteString("\r\n")
		encoded = encoded[76:]
	}

	if encoded != "" {
		buf.WriteString(encoded)
	}

	buf.WriteString("\r\n")
}

func writeTextPart(buf *bytes.Buffer, contentType, value string) {
	fmt.Fprintf(
		buf,
		"Content-Type: %s; charset=UTF-8\r\n",
		contentType,
	)

	buf.WriteString("Content-Transfer-Encoding: base64\r\n")
	buf.WriteString("\r\n")

	writeEncodedText(buf, value)
}

func writeAlternative(
	buf *bytes.Buffer,
	boundary string,
	textBody string,
	htmlBody string,
) {
	if textBody != "" {
		fmt.Fprintf(buf, "--%s\r\n", boundary)
		writeTextPart(buf, "text/plain", textBody)
	}

	if htmlBody != "" {
		fmt.Fprintf(buf, "--%s\r\n", boundary)
		writeTextPart(buf, "text/html", htmlBody)
	}

	fmt.Fprintf(buf, "--%s--\r\n", boundary)
}

type FileAttachment struct {
	Name        string
	ContentType string
	Data        []byte
}

func loadAttachments(paths []string) ([]FileAttachment, error) {
	var result []FileAttachment

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read attachment %s: %w", path, err)
		}

		name := filepath.Base(path)
		contentType := mime.TypeByExtension(filepath.Ext(name))

		if contentType == "" {
			contentType = "application/octet-stream"
		}

		result = append(result, FileAttachment{
			Name:        name,
			ContentType: contentType,
			Data:        data,
		})
	}

	return result, nil
}

func writeAttachment(
	buf *bytes.Buffer,
	boundary string,
	attachment FileAttachment,
) {
	fmt.Fprintf(buf, "--%s\r\n", boundary)

	fmt.Fprintf(buf, "Content-Type: %s\r\n", attachment.ContentType)
	buf.WriteString("Content-Transfer-Encoding: base64\r\n")

	disposition := mime.FormatMediaType(
		"attachment",
		map[string]string{"filename": attachment.Name},
	)

	fmt.Fprintf(buf, "Content-Disposition: %s\r\n\r\n", disposition)

	encoded := base64.StdEncoding.EncodeToString(attachment.Data)

	for len(encoded) > 76 {
		buf.WriteString(encoded[:76])
		buf.WriteString("\r\n")
		encoded = encoded[76:]
	}

	if encoded != "" {
		buf.WriteString(encoded)
	}

	buf.WriteString("\r\n")
}

// SMTP sender
func SendMail(
	ctx context.Context,
	opts *Options,
	message []byte,
	recipients []string,
) error {
	address := net.JoinHostPort(
		opts.SMTPHost,
		strconv.Itoa(opts.SMTPPort),
	)

	dialer := &net.Dialer{
		Timeout: opts.Timeout,
	}

	tlsConfig := &tls.Config{
		ServerName: opts.SMTPHost,
		MinVersion: tls.VersionTLS12,
	}

	var conn net.Conn
	var err error

	switch opts.SMTPSecurity {
	case "ssl":
		conn, err = tls.DialWithDialer(
			dialer,
			"tcp",
			address,
			tlsConfig,
		)

	case "starttls", "none":
		conn, err = dialer.DialContext(ctx, "tcp", address)

	default:
		return fmt.Errorf("unsupported security mode: %s", opts.SMTPSecurity)
	}

	if err != nil {
		return fmt.Errorf("connect SMTP server: %w", err)
	}

	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(opts.Timeout))

	client, err := smtp.NewClient(conn, opts.SMTPHost)
	if err != nil {
		return fmt.Errorf("initialize SMTP client: %w", err)
	}
	defer client.Close()

	if opts.Verbose {
		fmt.Printf("Connected to %s\n", address)
	}

	if opts.SMTPSecurity == "starttls" {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return errors.New("SMTP server does not support STARTTLS")
		}

		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}

		if opts.Verbose {
			fmt.Println("STARTTLS enabled")
		}
	}

	auth := smtp.PlainAuth(
		"",
		opts.Username,
		opts.Password,
		opts.SMTPHost,
	)

	if err := client.Auth(auth); err != nil {
		return fmt.Errorf("SMTP authentication: %w", err)
	}

	if opts.Verbose {
		fmt.Println("SMTP authentication successful")
	}

	from, err := mail.ParseAddress(opts.From)
	if err != nil {
		return fmt.Errorf("invalid sender address: %w", err)
	}

	if err := client.Mail(from.Address); err != nil {
		return fmt.Errorf("SMTP MAIL: %w", err)
	}

	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("SMTP RCPT %s: %w", recipient, err)
		}
	}

	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}

	if _, err := writer.Write(message); err != nil {
		_ = writer.Close()
		return fmt.Errorf("write SMTP message: %w", err)
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("finish SMTP message: %w", err)
	}

	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP QUIT: %w", err)
	}

	if opts.Verbose {
		fmt.Println("SMTP message accepted")
	}

	return nil
}
