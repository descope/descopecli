package project

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/descope/descopecli/shared"
	"github.com/descope/go-sdk/descope"
)

func Import(args []string) error {
	return runImporter(args, false)
}

func Validate(args []string) error {
	return runImporter(args, true)
}

func runImporter(args []string, validate bool) error {
	root := Flags.Path
	if root == "" {
		root = "project-" + args[0]
	} else {
		root = filepath.Clean(root)
	}
	if info, err := os.Stat(root); os.IsNotExist(err) || !info.IsDir() {
		return errors.New("snapshot path does not exist: " + root)
	}

	im := importer{root: root}
	return im.Run(validate)
}

type importer struct {
	root  string
	files map[string]any
}

func (im *importer) Run(validate bool) (err error) {
	shared.PrintProgress("Reading snapshot files:")

	im.files = map[string]any{}
	if err := im.readFiles(im.root); err != nil {
		return err
	}

	if Flags.Debug {
		WriteDebugFile(im.root, "debug/import.log", im.files)
	}

	var secrets *descope.SnapshotSecrets
	if Flags.SecretsInput != "" {
		secrets, err = im.readSecrets(Flags.SecretsInput)
		if err != nil {
			return err
		}
	}

	if validate {
		req := &descope.ValidateSnapshotRequest{Files: im.files, InputSecrets: secrets}
		return im.Validate(req)
	}

	var excludes []descope.SnapshotExclude
	for _, e := range Flags.Excludes {
		v := strings.TrimSpace(e)
		if v == "" {
			continue
		}
		shared.PrintProgress("Excluding " + v + " from import...")
		excludes = append(excludes, descope.SnapshotExclude(v))
	}
	req := &descope.ImportSnapshotRequest{Files: im.files, InputSecrets: secrets, Excludes: excludes}
	return im.Import(req)
}

func (im *importer) Import(req *descope.ImportSnapshotRequest) error {
	shared.PrintProgress("Importing snapshot...")
	if Flags.Async {
		return im.importAsync(req)
	}
	if err := shared.Descope.Management.Project().ImportSnapshot(context.Background(), req); err != nil {
		return err
	}
	shared.PrintProgress("Done")
	return nil
}

func (im *importer) importAsync(req *descope.ImportSnapshotRequest) error {
	if Flags.Timeout <= 0 {
		return errors.New("the --timeout flag must be a positive duration such as 300s or 45m")
	}
	ctx := context.Background()
	project := shared.Descope.Management.Project()
	started, err := project.ImportSnapshotAsync(ctx, req)
	if err != nil {
		if descopeErr := descope.AsError(err); descopeErr != nil && descopeErr.Info[descope.ErrorInfoKeys.HTTPResponseStatusCode] == http.StatusConflict {
			return errors.New("another snapshot import is already running on this project, wait for it to finish and try again")
		}
		return err
	}

	deadline := time.Now().Add(Flags.Timeout)
	pollCtx, cancelPolls := context.WithDeadline(ctx, deadline)
	defer cancelPolls()
	for {
		process, err := project.GetImportSnapshotProcess(pollCtx, started.ImportID)
		switch {
		case descope.IsNotFoundError(err):
			return fmt.Errorf("the snapshot import status is no longer available, the import may have finished and it is safe to run it again: %w", err)
		case err != nil && !isTransientError(err):
			return fmt.Errorf("failed to check the snapshot import status, the import may still be running on the server and it is safe to run it again: %w", err)
		case err != nil:
		case process.Status == descope.ImportSnapshotStatusCompleted:
			shared.PrintProgress("Done")
			return nil
		case process.Status == descope.ImportSnapshotStatusFailed:
			printImportFailure(process)
			return errors.New("snapshot import failed")
		}
		if time.Now().After(deadline) && err != nil {
			return fmt.Errorf("snapshot import did not finish within %s, it may still be running on the server and it is safe to run it again: %w", Flags.Timeout, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("snapshot import did not finish within %s, it may still be running on the server and it is safe to run it again", Flags.Timeout)
		}
		time.Sleep(importPollInterval)
	}
}

var importPollInterval = 5 * time.Second

func isTransientError(err error) bool {
	descopeErr := descope.AsError(err)
	if descopeErr == nil || descopeErr.Is(descope.ErrInvalidResponse) {
		return true
	}
	statusCode, _ := descopeErr.Info[descope.ErrorInfoKeys.HTTPResponseStatusCode].(int)
	return statusCode == http.StatusTooManyRequests || statusCode >= http.StatusInternalServerError
}

func printImportFailure(process *descope.ImportSnapshotProcess) {
	if shared.Flags.Json {
		shared.PrintIndented(process)
		os.Exit(1)
	}
	shared.PrintProgress("Import failed: " + process.Error)
	for _, step := range process.Steps {
		for _, failure := range step.Failures {
			if failure.Item == "" {
				shared.PrintItem(step.Name + ": " + failure.Error)
			} else {
				shared.PrintItem(step.Name + ": " + failure.Item + ": " + failure.Error)
			}
		}
	}
}

func (im *importer) Validate(req *descope.ValidateSnapshotRequest) error {
	shared.PrintProgress("Validating snapshot...")
	res, err := shared.Descope.Management.Project().ValidateSnapshot(context.Background(), req)
	if err != nil {
		return err
	}
	if res.Ok {
		shared.PrintProgress("Done")
		return nil
	}

	if shared.Flags.Json {
		shared.PrintIndented(res)
	} else {
		shared.PrintProgress("Validation failed:")
		for _, f := range res.Failures {
			shared.PrintItem(f)
		}
	}

	if Flags.FailuresOutput != "" {
		if err := im.writeFailures(Flags.FailuresOutput, res.Failures); err != nil {
			return err
		}
	}

	if Flags.SecretsOutput != "" && (len(res.MissingSecrets.Connectors) > 0 || len(res.MissingSecrets.OAuthProviders) > 0 || len(res.MissingSecrets.OutboundApps) > 0) {
		if err := im.writeSecrets(Flags.SecretsOutput, res.MissingSecrets); err != nil {
			return err
		}
	}

	shared.PrintProgress("Done")

	// differentiate between validation failures with status code 2, as opposed to 1 for all other errors
	os.Exit(2)
	return nil
}

func (im *importer) readFiles(path string) error {
	info, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("failed to read snapshot files from path %s: %w", path, err)
	}

	for _, entry := range info {
		basename := entry.Name()
		if im.shouldIgnorePath(basename) {
			continue
		}
		fullpath := filepath.Join(path, basename)
		if entry.IsDir() {
			if err := im.readFiles(fullpath); err != nil {
				return err
			}
		} else {
			if err := im.readFile(fullpath); err != nil {
				return err
			}
		}
	}

	return nil
}

func (im *importer) shouldIgnorePath(basename string) bool {
	return strings.HasPrefix(basename, "__MACOSX") || strings.HasPrefix(basename, ".")
}

func (im *importer) readFile(fullpath string) error {
	relpath, err := filepath.Rel(im.root, fullpath)
	if err != nil {
		return fmt.Errorf("failed to parse snapshot file path %s: %w", fullpath, err)
	}

	bytes, err := os.ReadFile(fullpath)
	if err != nil {
		return fmt.Errorf("failed to read snapshot file %s: %w", relpath, err)
	}

	skipped := false

	switch filepath.Ext(fullpath) {
	case ".json":
		var m map[string]any
		if err = json.Unmarshal(bytes, &m); err != nil {
			return fmt.Errorf("failed to convert snapshot json file %s: %w", relpath, err)
		}
		im.files[relpath] = m
	case ".txt", ".html":
		im.files[relpath] = string(bytes)
	case ".png", ".jpg", ".svg", ".webp":
		im.files[relpath] = base64.StdEncoding.EncodeToString(bytes)
	default:
		skipped = true
	}

	if !skipped {
		shared.PrintItem(relpath)
	}
	return nil
}

const (
	connectorPrefix   = "connector-"
	oauthPrefix       = "oauthprovider-"
	outboundAppPrefix = "outboundapp-"
)

type secretEntry struct {
	Name    string            `json:"name"`
	Secrets map[string]string `json:"secrets"`
}

func (im *importer) readSecrets(path string) (*descope.SnapshotSecrets, error) {
	var file map[string]*secretEntry

	shared.PrintProgress("Reading input secrets...")
	bytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read secrets input file %s: %w", path, err)
	}
	if err = json.Unmarshal(bytes, &file); err != nil {
		return nil, fmt.Errorf("failed to convert secrets input json %s: %w", path, err)
	}

	secrets := &descope.SnapshotSecrets{}
	for k, entry := range file {
		if after, ok := strings.CutPrefix(k, connectorPrefix); ok {
			id := after
			for typ, value := range entry.Secrets {
				secrets.Connectors = append(secrets.Connectors, &descope.SnapshotSecret{ID: id, Name: entry.Name, Type: typ, Value: value})
			}
		} else if after, ok := strings.CutPrefix(k, oauthPrefix); ok {
			id := after
			for typ, value := range entry.Secrets {
				secrets.OAuthProviders = append(secrets.OAuthProviders, &descope.SnapshotSecret{ID: id, Name: entry.Name, Type: typ, Value: value})
			}
		} else if after, ok := strings.CutPrefix(k, outboundAppPrefix); ok {
			id := after
			for typ, value := range entry.Secrets {
				secrets.OutboundApps = append(secrets.OutboundApps, &descope.SnapshotSecret{ID: id, Name: entry.Name, Type: typ, Value: value})
			}
		} else {
			return nil, fmt.Errorf("unexpected secret type: %s", k)
		}
	}

	found := len(secrets.Connectors) + len(secrets.OAuthProviders) + len(secrets.OutboundApps)
	if found == 0 {
		shared.PrintProgress("No secrets found in input")
	} else if found == 1 {
		shared.PrintProgress("Found 1 secret in input")
	} else {
		shared.PrintProgress(fmt.Sprintf("Found %d secrets in input", found))
	}

	return secrets, nil
}

func (im *importer) writeFailures(path string, failures []string) error {
	shared.PrintProgress("Writing failures output...")
	var b []byte
	for _, f := range failures {
		b = append(b, f...)
		b = append(b, '\n')
	}
	if err := os.WriteFile(path, b, 0644); err != nil {
		return fmt.Errorf("failed to write failures output file %s: %w", path, err)
	}
	return nil
}

func (im *importer) writeSecrets(path string, secrets *descope.SnapshotSecrets) error {
	shared.PrintProgress("Writing secrets output...")
	file := map[string]*secretEntry{}
	for _, v := range secrets.Connectors {
		key := connectorPrefix + v.ID
		if _, ok := file[key]; !ok {
			file[key] = &secretEntry{Name: v.Name, Secrets: map[string]string{}}
		}
		file[key].Secrets[v.Type] = ""
	}
	for _, v := range secrets.OAuthProviders {
		key := oauthPrefix + v.ID
		if _, ok := file[key]; !ok {
			file[key] = &secretEntry{Name: v.Name, Secrets: map[string]string{}}
		}
		file[key].Secrets[v.Type] = ""
	}
	for _, v := range secrets.OutboundApps {
		key := outboundAppPrefix + v.ID
		if _, ok := file[key]; !ok {
			file[key] = &secretEntry{Name: v.Name, Secrets: map[string]string{}}
		}
		file[key].Secrets[v.Type] = ""
	}

	b, _ := json.MarshalIndent(file, "", "  ")
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0644); err != nil {
		return fmt.Errorf("failed to write secrets output file %s: %w", path, err)
	}

	return nil
}
