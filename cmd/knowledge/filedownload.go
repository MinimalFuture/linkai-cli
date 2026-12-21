package knowledge

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/MinimalFuture/linkai-cli/internal/api"
	"github.com/MinimalFuture/linkai-cli/internal/cmdutil"
	"github.com/MinimalFuture/linkai-cli/internal/output"
	"github.com/MinimalFuture/linkai-cli/internal/permission"
)

const (
	fileDownloadPath     = "/cli/knowledge/file/download"
	downloadAllPageSize  = 100
	maxDuplicateSuffixes = 1000
)

type FileDownloadOptions struct {
	Factory *cmdutil.Factory
	Ctx     context.Context
	JSON    bool
	DryRun  bool

	Code   string
	FileID string
	All    bool
	Out    string
}

type DownloadedFile struct {
	FileID   string `json:"fileId"`
	FileName string `json:"fileName"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
}

type DownloadIssue struct {
	FileID   string `json:"fileId"`
	FileName string `json:"fileName"`
	Reason   string `json:"reason"`
}

type DownloadSummary struct {
	Downloaded []DownloadedFile `json:"downloaded"`
	Skipped    []DownloadIssue  `json:"skipped"`
	Failed     []DownloadIssue  `json:"failed"`
}

func NewCmdKnowledgeFileDownload(f *cmdutil.Factory, runF func(*FileDownloadOptions) error) *cobra.Command {
	opts := &FileDownloadOptions{Factory: f}

	cmd := &cobra.Command{
		Use:   "download <kb_code>",
		Short: "Download original files from a knowledge base",
		Long: "Download the original uploaded file of a knowledge base entry. Use --file-id for one " +
			"file (ids come from `linkai knowledge files <kb_code>`) or --all for every downloadable " +
			"file. Only uploaded documents, QA and table files can be downloaded; website, article " +
			"and other imported sources have no original file.",
		Example: "  linkai knowledge file download kb_xxx --file-id 1234 --out ./docs/\n" +
			"  linkai knowledge file download kb_xxx --all --out ./kb_xxx --json",
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			permission.RequiredKey: permission.KnowledgeRead.String(),
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Ctx = cmd.Context()
			opts.Code = args[0]
			if (opts.FileID == "") == !opts.All {
				return output.ErrValidation("specify exactly one of --file-id or --all")
			}
			if runF != nil {
				return runF(opts)
			}
			return fileDownloadRun(opts)
		},
	}

	cmd.Flags().BoolVar(&opts.JSON, "json", false, "output in JSON format")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "print request without executing")
	cmd.Flags().StringVar(&opts.FileID, "file-id", "", "id of the file to download")
	cmd.Flags().BoolVar(&opts.All, "all", false, "download every downloadable file in the knowledge base")
	cmd.Flags().StringVarP(&opts.Out, "out", "o", "", "output file or directory (default: current directory)")

	return cmd
}

func fileDownloadRun(opts *FileDownloadOptions) error {
	f := opts.Factory

	if opts.DryRun {
		params := url.Values{"code": {opts.Code}}
		if opts.All {
			params.Set("file_id", "<each downloadable file>")
		} else {
			params.Set("file_id", opts.FileID)
		}
		return output.PrintDryRun(f.IOStreams.Out, output.DryRunInfo{
			Method: "GET",
			URL:    fileDownloadPath,
			Params: params,
		})
	}

	client, err := f.APIClient()
	if err != nil {
		return err
	}
	if opts.All {
		return downloadAll(opts, client)
	}

	saved, err := downloadOne(opts.Ctx, client, opts.Code, opts.FileID, "", opts.Out, false)
	if err != nil {
		return fmt.Errorf("failed to download file: %w", err)
	}
	if opts.JSON {
		return output.PrintJSON(f.IOStreams.Out, saved)
	}
	fmt.Fprintf(f.IOStreams.Out, "Saved %s (%d bytes)\n", saved.Path, saved.Size)
	return nil
}

func downloadAll(opts *FileDownloadOptions, client *api.Client) error {
	f := opts.Factory
	dir := opts.Out
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return output.ErrValidation("cannot create output directory %q: %v", dir, err)
	}

	summary := DownloadSummary{Downloaded: []DownloadedFile{}, Skipped: []DownloadIssue{}, Failed: []DownloadIssue{}}
	for page := 1; ; page++ {
		params := url.Values{}
		params.Set("code", opts.Code)
		params.Set("pageNo", strconv.Itoa(page))
		params.Set("pageSize", strconv.Itoa(downloadAllPageSize))
		resp, err := client.Get(opts.Ctx, "/cli/knowledge/files", params)
		if err != nil {
			return fmt.Errorf("failed to list files: %w", err)
		}
		var result KnowledgeFileListResult
		if err := resp.Decode(&result); err != nil {
			return fmt.Errorf("failed to parse response: %w", err)
		}

		for _, file := range result.List {
			if !file.Downloadable {
				summary.Skipped = append(summary.Skipped, DownloadIssue{file.FileID, file.FileName, "no original file"})
				continue
			}
			saved, err := downloadOne(opts.Ctx, client, opts.Code, file.FileID, file.FileName, dir, true)
			if err != nil {
				summary.Failed = append(summary.Failed, DownloadIssue{file.FileID, file.FileName, err.Error()})
				fmt.Fprintf(f.IOStreams.ErrOut, "failed  %s: %v\n", file.FileName, err)
				continue
			}
			summary.Downloaded = append(summary.Downloaded, *saved)
			fmt.Fprintf(f.IOStreams.ErrOut, "saved   %s\n", saved.Path)
		}

		if len(result.List) < downloadAllPageSize || page*downloadAllPageSize >= result.Total {
			break
		}
	}

	if opts.JSON {
		if err := output.PrintJSON(f.IOStreams.Out, summary); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(f.IOStreams.Out, "Downloaded %d, skipped %d, failed %d -> %s\n",
			len(summary.Downloaded), len(summary.Skipped), len(summary.Failed), dir)
	}
	if len(summary.Failed) > 0 {
		return output.Errorf("%d file(s) failed to download", len(summary.Failed))
	}
	return nil
}

// downloadOne fetches a file and writes it to out. When out is empty or an
// existing directory (or intoDir is set) the file is placed inside it under
// its original name, with a numeric suffix if that name is taken.
func downloadOne(ctx context.Context, client *api.Client, code, fileID, knownName, out string, intoDir bool) (*DownloadedFile, error) {
	dl, err := client.Download(ctx, fileDownloadPath, url.Values{"code": {code}, "file_id": {fileID}})
	if err != nil {
		return nil, err
	}
	defer dl.Body.Close()

	name := dl.FileName
	if name == "" {
		name = knownName
	}
	target, err := resolveTarget(out, sanitizeFileName(name, fileID), intoDir)
	if err != nil {
		return nil, err
	}
	size, err := writeFileAtomic(target, dl.Body)
	if err != nil {
		return nil, err
	}
	return &DownloadedFile{FileID: fileID, FileName: name, Path: target, Size: size}, nil
}

func resolveTarget(out, name string, intoDir bool) (string, error) {
	if out == "" {
		out = "."
	}
	isDir := intoDir || strings.HasSuffix(out, "/") || strings.HasSuffix(out, string(os.PathSeparator))
	if st, err := os.Stat(out); err == nil && st.IsDir() {
		isDir = true
	}
	if !isDir {
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return "", output.ErrValidation("cannot create directory for %q: %v", out, err)
		}
		return out, nil
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", output.ErrValidation("cannot create output directory %q: %v", out, err)
	}
	return uniquePath(filepath.Join(out, name))
}

func uniquePath(p string) (string, error) {
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p, nil
	}
	ext := filepath.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 1; i < maxDuplicateSuffixes; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate, nil
		}
	}
	return "", output.Errorf("too many files named like %q", p)
}

// writeFileAtomic streams body to a temporary file next to target and renames
// it into place, so an interrupted download never leaves a truncated file.
func writeFileAtomic(target string, body io.Reader) (int64, error) {
	tmp := target + ".part"
	fh, err := os.Create(tmp)
	if err != nil {
		return 0, output.Errorf("cannot write %q: %v", target, err)
	}
	size, copyErr := io.Copy(fh, body)
	closeErr := fh.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmp)
		if copyErr != nil {
			return 0, output.ErrNetwork("download interrupted: %v", copyErr)
		}
		return 0, output.Errorf("cannot write %q: %v", target, closeErr)
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return 0, output.Errorf("cannot write %q: %v", target, err)
	}
	return size, nil
}

var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// sanitizeFileName turns a server-provided name into a safe single path
// component; the name must never escape the output directory.
func sanitizeFileName(name, fallback string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case strings.ContainsRune(`/\:*?"<>|`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), " .")
	if s == "" {
		s = strings.Trim(fallback, " .")
		if s == "" || strings.ContainsAny(s, `/\`) {
			s = "file"
		}
	}
	stem := strings.ToUpper(strings.TrimSuffix(s, filepath.Ext(s)))
	if windowsReservedNames[stem] {
		s = "_" + s
	}
	if runes := []rune(s); len(runes) > 200 {
		ext := []rune(filepath.Ext(s))
		if len(ext) > 20 {
			ext = nil
		}
		s = string(runes[:200-len(ext)]) + string(ext)
	}
	return s
}
