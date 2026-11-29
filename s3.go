package main

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxKeyBytes              = 1024
	maxCreateBucketBodyBytes = 64 << 10
	// S3 always includes milliseconds in listing timestamps.
	listTimeFormat = "2006-01-02T15:04:05.000Z"
)

// checksumMismatch is the algorithm, e.g. "SHA256", of an x-amz-checksum-*
// value that the body does not match.
type checksumMismatch string

func (a checksumMismatch) Error() string {
	return "payload does not match x-amz-checksum-" + strings.ToLower(string(a))
}

// invalidRequest is S3's 400 InvalidRequest, with its message.
type invalidRequest string

func (m invalidRequest) Error() string { return string(m) }

type listBucketResult struct {
	XMLName               xml.Name      `xml:"ListBucketResult"`
	Xmlns                 string        `xml:"xmlns,attr"`
	Name                  string        `xml:"Name"`
	Prefix                string        `xml:"Prefix"`
	Delimiter             string        `xml:"Delimiter,omitempty"`
	EncodingType          string        `xml:"EncodingType,omitempty"`
	StartAfter            string        `xml:"StartAfter,omitempty"`
	ContinuationToken     string        `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string        `xml:"NextContinuationToken,omitempty"`
	KeyCount              int           `xml:"KeyCount"`
	MaxKeys               int           `xml:"MaxKeys"`
	IsTruncated           bool          `xml:"IsTruncated"`
	Contents              []listContent `xml:"Contents"`
	CommonPrefixes        []listPrefix  `xml:"CommonPrefixes"`
}

type listPrefix struct {
	Prefix string `xml:"Prefix"`
}

type listContent struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int    `xml:"Size"`
}

// s3Error is S3's error document. SDKs map Code to typed exceptions, e.g.
// boto3's NoSuchKey, so the codes must match S3's.
type s3Error struct {
	XMLName    xml.Name `xml:"Error"`
	Code       string   `xml:"Code"`
	Message    string   `xml:"Message"`
	BucketName string   `xml:"BucketName,omitempty"`
	Key        string   `xml:"Key,omitempty"`
	Resource   string   `xml:"Resource"`
}

// createBucketConfiguration is CreateBucket's optional request body. featherd
// has no regions, so LocationConstraint is accepted and ignored.
type createBucketConfiguration struct {
	XMLName            xml.Name `xml:"CreateBucketConfiguration"`
	LocationConstraint string   `xml:"LocationConstraint"`
}

// listRequest is a parsed ListObjectsV2 request. Its fields are echoed back
// in the response.
type listRequest struct {
	Bucket            string
	Prefix            string
	Delimiter         string
	StartAfter        string
	ContinuationToken string
	EncodingType      string
	MaxKeys           int
}

// newHandler serves S3 requests against buckets.
func newHandler(buckets Buckets) http.Handler {
	// Not an http.ServeMux: it would redirect keys containing "//", "." or ".."
	// segments to a cleaned path, making those keys unreachable.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			writeNotImplemented(w, r, "ListBuckets")
			return
		}
		bucket, key, bucketOnly, ok := splitRequestPath(r.URL.Path)
		if !ok {
			writeError(w, r, http.StatusBadRequest, "InvalidURI", "Expected /bucket or /bucket/key.")
			return
		}
		if !validBucketName(bucket) {
			writeError(w, r, http.StatusBadRequest, "InvalidBucketName", "The specified bucket is not valid.")
			return
		}
		if len(key) > maxKeyBytes {
			writeError(w, r, http.StatusBadRequest, "KeyTooLongError", "Your key is too long.")
			return
		}
		if feature := unsupportedRequest(r, bucketOnly); feature != "" {
			writeNotImplemented(w, r, feature)
			return
		}
		if bucketOnly && r.Method != http.MethodPut && (r.Method != http.MethodGet || r.URL.Query().Get("list-type") != "2") {
			writeNotImplemented(w, r, "bucket operations other than CreateBucket and GET ?list-type=2")
			return
		}
		// Rejected before the bucket lookup, so bad requests are reported as
		// such whether or not the bucket exists.
		switch r.Method {
		case http.MethodPut, http.MethodGet, http.MethodHead, http.MethodDelete:
		default:
			writeError(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
			return
		}
		if bucketOnly && r.Method == http.MethodPut {
			handleCreateBucket(w, r, buckets, bucket)
			return
		}
		store, err := buckets.Store(bucket)
		if err != nil {
			writeStoreResult(w, r, Object{}, err)
			return
		}
		if bucketOnly {
			handleList(w, r, store, bucket)
			return
		}
		switch r.Method {
		case http.MethodPut:
			handlePut(w, r, store, bucket, key)
		case http.MethodHead:
			handleHead(w, r, store, bucket, key)
		case http.MethodGet:
			handleGet(w, r, store, bucket, key)
		case http.MethodDelete:
			handleDelete(w, r, store, bucket, key)
		}
	})
}

func handleCreateBucket(w http.ResponseWriter, r *http.Request, buckets Buckets, bucket string) {
	if err := createBucket(buckets, r, bucket); err != nil {
		writeStoreResult(w, r, Object{}, err)
		return
	}
	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
}

func createBucket(buckets Buckets, r *http.Request, bucket string) error {
	body, err := readCapped(r.Body, maxCreateBucketBodyBytes)
	if errors.Is(err, errObjectTooLarge) {
		return errMalformedXML
	} else if err != nil {
		return err
	}
	if err := checkPayloadDigests(r, body); err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := xml.Unmarshal(body, &createBucketConfiguration{}); err != nil {
			return errMalformedXML
		}
	}
	return buckets.CreateBucket(bucket)
}

func handleList(w http.ResponseWriter, r *http.Request, store *Store, bucket string) {
	query := r.URL.Query()
	req := listRequest{
		Bucket:            bucket,
		Prefix:            query.Get("prefix"),
		Delimiter:         query.Get("delimiter"),
		StartAfter:        query.Get("start-after"),
		ContinuationToken: query.Get("continuation-token"),
		EncodingType:      query.Get("encoding-type"),
		MaxKeys:           maxListKeys,
	}
	if req.EncodingType != "" && req.EncodingType != "url" {
		writeError(w, r, http.StatusBadRequest, "InvalidArgument", "Invalid Encoding Method specified in Request")
		return
	}
	if raw := query.Get("max-keys"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			writeError(w, r, http.StatusBadRequest, "InvalidArgument", "Provided max-keys not an integer or within integer range")
			return
		}
		req.MaxKeys = min(parsed, maxListKeys)
	}
	after := req.StartAfter
	if req.ContinuationToken != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(req.ContinuationToken)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return
		}
		after = string(decoded)
	}
	var objects []Object
	var prefixes []string
	truncated := false
	if req.MaxKeys > 0 {
		var err error
		objects, prefixes, truncated, err = store.ListDelimited(bucket, req.Prefix, req.Delimiter, after, req.MaxKeys)
		if err != nil {
			writeStoreResult(w, r, Object{}, err)
			return
		}
	}
	writeListResult(w, req, objects, prefixes, truncated)
}

func handlePut(w http.ResponseWriter, r *http.Request, store *Store, bucket, key string) {
	ifNoneMatch := r.Header.Get("If-None-Match")
	if ifNoneMatch != "" && ifNoneMatch != "*" {
		writeNotImplemented(w, r, "If-None-Match values other than *")
		return
	}
	body, err := readCapped(r.Body, store.maxObjectBytes)
	if err != nil {
		writeStoreResult(w, r, Object{}, err)
		return
	}
	if err := checkPayloadDigests(r, body); err != nil {
		writeStoreResult(w, r, Object{}, err)
		return
	}
	obj, err := store.Put(bucket, key, body, r.Header.Get("Content-Type"), optionalHeader(r, "If-Match"), ifNoneMatch == "*")
	writeStoreResult(w, r, obj, err)
}

func handleHead(w http.ResponseWriter, r *http.Request, store *Store, bucket, key string) {
	obj, err := store.Head(bucket, key)
	if err == nil {
		err = requestConditions(r).check(obj.ETag)
	}
	if err != nil {
		writeStoreResult(w, r, obj, err)
		return
	}
	writeObjectHeaders(w, obj, obj.Size)
	w.WriteHeader(http.StatusOK)
}

func handleGet(w http.ResponseWriter, r *http.Request, store *Store, bucket, key string) {
	obj, start, end, partial, err := store.GetRangeIf(bucket, key, r.Header.Get("Range"), requestConditions(r))
	if errors.Is(err, errInvalidRange) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", obj.Size))
		writeError(w, r, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable")
		return
	}
	if err != nil {
		writeStoreResult(w, r, obj, err)
		return
	}
	writeObjectHeaders(w, obj, len(obj.Body))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, obj.Size))
		w.WriteHeader(http.StatusPartialContent)
	}
	_, _ = w.Write(obj.Body)
}

func handleDelete(w http.ResponseWriter, r *http.Request, store *Store, bucket, key string) {
	if err := store.Delete(bucket, key, optionalHeader(r, "If-Match")); err != nil {
		writeStoreResult(w, r, Object{}, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func optionalHeader(r *http.Request, name string) *string {
	if h := r.Header.Get(name); h != "" {
		return &h
	}
	return nil
}

func writeObjectHeaders(w http.ResponseWriter, obj Object, contentLength int) {
	h := w.Header()
	h.Set("ETag", obj.ETag)
	h.Set("Last-Modified", lastModifiedHeader(obj))
	h.Set("Accept-Ranges", acceptRanges(obj))
	h.Set("Content-Type", obj.ContentType)
	h.Set("Content-Length", strconv.Itoa(contentLength))
}

func needsURLEncoding(req listRequest, objects []Object, prefixes []string) bool {
	if req.EncodingType == "url" {
		return true
	}
	if !xmlSafeString(req.Prefix) || !xmlSafeString(req.Delimiter) || !xmlSafeString(req.StartAfter) {
		return true
	}
	for _, obj := range objects {
		if !xmlSafeString(obj.Key) {
			return true
		}
	}
	for _, p := range prefixes {
		if !xmlSafeString(p) {
			return true
		}
	}
	return false
}

func writeListResult(w http.ResponseWriter, req listRequest, objects []Object, prefixes []string, truncated bool) {
	encode := func(s string) string { return s }
	if needsURLEncoding(req, objects, prefixes) {
		req.EncodingType = "url"
		encode = url.QueryEscape
	}
	result := listBucketResult{
		Xmlns:             "http://s3.amazonaws.com/doc/2006-03-01/",
		Name:              req.Bucket,
		Prefix:            encode(req.Prefix),
		Delimiter:         encode(req.Delimiter),
		EncodingType:      req.EncodingType,
		StartAfter:        encode(req.StartAfter),
		ContinuationToken: req.ContinuationToken,
		KeyCount:          len(objects) + len(prefixes),
		MaxKeys:           req.MaxKeys,
		IsTruncated:       truncated,
		Contents:          make([]listContent, 0, len(objects)),
	}
	if truncated {
		// The last entry in key order, so the next page resumes after it. A
		// common prefix as the token skips the rest of its keys.
		var last string
		if len(objects) > 0 {
			last = objects[len(objects)-1].Key
		}
		if len(prefixes) > 0 {
			last = max(last, prefixes[len(prefixes)-1])
		}
		if last != "" {
			result.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(last))
		}
	}
	for _, p := range prefixes {
		result.CommonPrefixes = append(result.CommonPrefixes, listPrefix{Prefix: encode(p)})
	}
	for _, obj := range objects {
		result.Contents = append(result.Contents, listContent{
			Key:          encode(obj.Key),
			LastModified: time.Unix(obj.Mtime, 0).UTC().Format(listTimeFormat),
			ETag:         obj.ETag,
			Size:         obj.Size,
		})
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(result)
}

func writeStoreResult(w http.ResponseWriter, r *http.Request, obj Object, err error) {
	var mismatch checksumMismatch
	var invalid invalidRequest
	switch {
	case err == nil:
		if obj.ETag != "" {
			w.Header().Set("ETag", obj.ETag)
		}
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, errNotFound):
		writeError(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	case errors.Is(err, errNoSuchBucket):
		writeError(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
	case errors.Is(err, errBucketExists):
		writeError(w, r, http.StatusConflict, "BucketAlreadyOwnedByYou", "Your previous request to create the named bucket succeeded and you already own it.")
	case errors.Is(err, errMalformedXML):
		writeError(w, r, http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.")
	case errors.Is(err, errPreconditionFailed):
		writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
	case errors.Is(err, errNotModified):
		// Like S3, a 304 has the object's validators but no body.
		w.Header().Set("ETag", obj.ETag)
		w.Header().Set("Last-Modified", lastModifiedHeader(obj))
		w.WriteHeader(http.StatusNotModified)
	case errors.Is(err, errObjectTooLarge):
		// S3 reports EntityTooLarge as 400, not 413.
		writeError(w, r, http.StatusBadRequest, "EntityTooLarge", "Your proposed upload exceeds the maximum allowed size")
	case errors.Is(err, errBadDigest):
		writeError(w, r, http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
	case errors.Is(err, errSHA256Mismatch):
		writeError(w, r, http.StatusBadRequest, "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed.")
	case errors.As(err, &mismatch):
		writeError(w, r, http.StatusBadRequest, "BadDigest", "The "+string(mismatch)+" you specified did not match the calculated checksum.")
	case errors.As(err, &invalid):
		writeError(w, r, http.StatusBadRequest, "InvalidRequest", string(invalid))
	default:
		writeError(w, r, http.StatusInternalServerError, "InternalError", err.Error())
	}
}

func writeNotImplemented(w http.ResponseWriter, r *http.Request, feature string) {
	writeError(w, r, http.StatusNotImplemented, "NotImplemented", "A header or query you provided implies functionality that is not implemented: "+feature)
}

// writeError sends an S3 XML error document. HEAD responses carry no body,
// as in S3, so clients see only the status.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	doc := s3Error{Code: code, Message: message, Resource: r.URL.Path}
	if bucket, key, _, ok := splitRequestPath(r.URL.Path); ok {
		doc.BucketName, doc.Key = bucket, key
	}
	body, err := xml.Marshal(doc)
	if err != nil {
		body = []byte("<Error><Code>InternalError</Code></Error>")
	}
	body = append([]byte(xml.Header), body...)
	w.Header().Set("Content-Type", "application/xml")
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func lastModifiedHeader(obj Object) string {
	return time.Unix(obj.Mtime, 0).UTC().Format(http.TimeFormat)
}

// acceptRanges is the Accept-Ranges header for obj: a compressed entry ignores
// Range and is always sent whole.
func acceptRanges(obj Object) string {
	if obj.Compressed {
		return "none"
	}
	return "bytes"
}

// etagMatches reports whether an If-Match header value, "*" or a
// comma-separated list of ETags, matches an existing object's ETag. Weak
// ETags (W/"...") never match, as If-Match uses the strong comparison.
func etagMatches(ifMatch, etag string) bool {
	return etagListMatches(ifMatch, etag, false)
}

// etagListMatches reports whether header, "*" or a comma-separated list of
// ETags, matches etag. weak allows W/"..." tags to match, for If-None-Match.
// Unquoted ETags are accepted, as S3 does.
func etagListMatches(header, etag string, weak bool) bool {
	want := strings.Trim(etag, `"`)
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" {
			return true
		}
		if strings.HasPrefix(tag, "W/") {
			if !weak {
				continue
			}
			tag = tag[2:]
		}
		if tag != "" && strings.Trim(tag, `"`) == want {
			return true
		}
	}
	return false
}

// conditions holds a GET or HEAD request's If-Match and If-None-Match
// header values, "" if absent.
type conditions struct {
	ifMatch, ifNoneMatch string
}

func requestConditions(r *http.Request) conditions {
	return conditions{ifMatch: r.Header.Get("If-Match"), ifNoneMatch: r.Header.Get("If-None-Match")}
}

// check returns errPreconditionFailed if If-Match doesn't match etag, or
// else errNotModified if If-None-Match does, as S3 does for GET and HEAD.
func (c conditions) check(etag string) error {
	if c.ifMatch != "" && !etagMatches(c.ifMatch, etag) {
		return errPreconditionFailed
	}
	if c.ifNoneMatch != "" && etagListMatches(c.ifNoneMatch, etag, true) {
		return errNotModified
	}
	return nil
}

func splitRequestPath(p string) (bucket, key string, bucketOnly bool, ok bool) {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "", "", false, false
	}
	bucket, key, hasKey := strings.Cut(p, "/")
	if bucket == "" {
		return "", "", false, false
	}
	return bucket, key, !hasKey || key == "", true
}

// validBucketName applies S3's naming rules for general purpose buckets:
// https://docs.aws.amazon.com/AmazonS3/latest/userguide/bucketnamingrules.html
func validBucketName(name string) bool {
	if len(name) < 3 || len(name) > 63 || strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && ((c != '.' && c != '-') || i == 0 || i == len(name)-1) {
			return false
		}
	}
	for _, reserved := range []string{"xn--", "sthree-", "amzn-s3-demo-"} {
		if strings.HasPrefix(name, reserved) {
			return false
		}
	}
	for _, reserved := range []string{"-s3alias", "--ol-s3", ".mrap", "--x-s3", "--table-s3"} {
		if strings.HasSuffix(name, reserved) {
			return false
		}
	}
	// Names formatted as IPv4 addresses, e.g. 192.168.5.4.
	labels := strings.Split(name, ".")
	if len(labels) != 4 {
		return true
	}
	for _, label := range labels {
		if strings.Trim(label, "0123456789") != "" {
			return true
		}
	}
	return false
}

func parseRangeHeader(header string, size int) (start, end int, partial bool, err error) {
	if header == "" {
		return 0, size, false, nil
	}
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, 0, false, errInvalidRange
	}
	left, right, ok := strings.Cut(spec, "-")
	if !ok || (left == "" && right == "") {
		return 0, 0, false, errInvalidRange
	}
	switch {
	case left == "":
		suffix, err := strconv.Atoi(right)
		if errors.Is(err, strconv.ErrRange) && right[0] != '-' {
			// A suffix longer than any int still asks for the whole object.
			suffix, err = size, nil
		}
		if err != nil || suffix <= 0 || size == 0 {
			return 0, 0, false, errInvalidRange
		}
		return size - min(suffix, size), size, true, nil
	case right == "":
		start, err := strconv.Atoi(left)
		if err != nil || start < 0 || start >= size {
			return 0, 0, false, errInvalidRange
		}
		return start, size, true, nil
	default:
		start, err := strconv.Atoi(left)
		if err != nil || start < 0 || start >= size {
			return 0, 0, false, errInvalidRange
		}
		endInclusive, err := strconv.Atoi(right)
		if errors.Is(err, strconv.ErrRange) && right[0] != '-' {
			// An end beyond int range is past the object; clamp it like any other.
			endInclusive, err = math.MaxInt, nil
		}
		if err != nil || endInclusive < start {
			return 0, 0, false, errInvalidRange
		}
		return start, min(endInclusive, size-1) + 1, true, nil
	}
}

func xmlSafeString(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r != '\t' && r != '\n' && r != '\r' &&
			(r < 0x20 || r > 0xd7ff && r < 0xe000 || r > 0xfffd && r < 0x10000) {
			return false
		}
	}
	return true
}

// Query parameters featherd understands, or can safely ignore, per request kind.
// Anything else names an S3 subresource or option (?tagging, ?acl, ?uploadId,
// ?versionId, ...) that would otherwise be handled as a plain object
// operation, e.g. PUT ?tagging overwriting the object with the tagging XML.
var (
	listQueryParams   = map[string]bool{"list-type": true, "prefix": true, "start-after": true, "continuation-token": true, "max-keys": true, "encoding-type": true, "fetch-owner": true, "delimiter": true, "x-id": true}
	objectQueryParams = map[string]bool{"x-id": true}
)

// unsupportedRequest names the first S3 feature r relies on that featherd
// would otherwise silently mishandle, or returns "".
func unsupportedRequest(r *http.Request, bucketOnly bool) string {
	allowed := objectQueryParams
	if bucketOnly {
		allowed = listQueryParams
		if r.Method == http.MethodPut {
			// CreateBucket takes no query parameters; ?versioning, ?policy and
			// the like are other bucket operations.
			allowed = nil
		}
	}
	for name := range r.URL.Query() {
		lower := strings.ToLower(name)
		// Presigned URL parameters and GET response-header overrides don't affect stored data.
		if allowed[name] || strings.HasPrefix(lower, "x-amz-") || !bucketOnly && strings.HasPrefix(name, "response-") {
			continue
		}
		return "query parameter " + name
	}
	if bucketOnly && r.Method == http.MethodPut && strings.EqualFold(r.Header.Get("X-Amz-Bucket-Object-Lock-Enabled"), "true") {
		return "x-amz-bucket-object-lock-enabled"
	}
	if r.Method == http.MethodPut {
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			return "x-amz-copy-source"
		}
		// There is no website endpoint to serve the redirect from, and no
		// metadata column to keep it in.
		if amzValue(r, "x-amz-website-redirect-location") != "" {
			return "x-amz-website-redirect-location"
		}
		if strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "aws-chunked") ||
			strings.HasPrefix(amzValue(r, "x-amz-content-sha256"), "STREAMING-") ||
			r.Header.Get("X-Amz-Decoded-Content-Length") != "" ||
			r.Header.Get("X-Amz-Trailer") != "" {
			return "aws-chunked payloads"
		}
	}
	return ""
}

// amzValues returns the non-empty values of the x-amz-* parameter name from
// the headers and then the query string. Signatures are checked, if at all,
// by sigV4Auth before the handler runs.
func amzValues(r *http.Request, name string) []string {
	var values []string
	if v := r.Header.Get(name); v != "" {
		values = append(values, v)
	}
	for key, vs := range r.URL.Query() {
		if strings.EqualFold(key, name) {
			for _, v := range vs {
				if v != "" {
					values = append(values, v)
				}
			}
		}
	}
	return values
}

// amzValue returns the first of amzValues, or "".
func amzValue(r *http.Request, name string) string {
	if values := amzValues(r, name); len(values) > 0 {
		return values[0]
	}
	return ""
}

var (
	crc32Castagnoli = crc32.MakeTable(crc32.Castagnoli)
	crc64NVME       = crc64.MakeTable(0x9a6c9329ac4bc9b5)
)

// checksumAlgorithms are S3's x-amz-checksum-* algorithms. Each value is the
// base64 of the big-endian digest.
var checksumAlgorithms = []struct {
	name string
	sum  func([]byte) []byte
}{
	{"CRC32", func(b []byte) []byte { return binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)) }},
	{"CRC32C", func(b []byte) []byte { return binary.BigEndian.AppendUint32(nil, crc32.Checksum(b, crc32Castagnoli)) }},
	{"CRC64NVME", func(b []byte) []byte { return binary.BigEndian.AppendUint64(nil, crc64.Checksum(b, crc64NVME)) }},
	{"SHA1", func(b []byte) []byte { s := sha1.Sum(b); return s[:] }},
	{"SHA256", func(b []byte) []byte { s := sha256.Sum256(b); return s[:] }},
}

// checkPayloadDigests verifies the body against Content-MD5, a hex
// x-amz-content-sha256 and any x-amz-checksum-* value, as S3 does, so a
// corrupted upload is not stored. The x-amz-* values may also come from the
// query string; every digest value given is checked.
func checkPayloadDigests(r *http.Request, body []byte) error {
	if want := r.Header.Get("Content-MD5"); want != "" {
		sum := md5.Sum(body)
		if want != base64.StdEncoding.EncodeToString(sum[:]) {
			return errBadDigest
		}
	}
	// Other values (UNSIGNED-PAYLOAD) carry no digest; STREAMING-* is rejected earlier.
	for _, want := range amzValues(r, "x-amz-content-sha256") {
		if len(want) != sha256.Size*2 {
			continue
		}
		sum := sha256.Sum256(body)
		if !strings.EqualFold(want, hex.EncodeToString(sum[:])) {
			return errSHA256Mismatch
		}
	}
	used := ""
	for _, alg := range checksumAlgorithms {
		param := "x-amz-checksum-" + strings.ToLower(alg.name)
		values := amzValues(r, param)
		if len(values) == 0 {
			continue
		}
		if used != "" {
			return invalidRequest("Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.")
		}
		used = alg.name
		sum := alg.sum(body)
		for _, want := range values {
			got, err := base64.StdEncoding.DecodeString(want)
			if err != nil || len(got) != len(sum) {
				return invalidRequest("Value for " + param + " header is invalid.")
			}
			if !bytes.Equal(got, sum) {
				return checksumMismatch(alg.name)
			}
		}
	}
	if sdk := amzValue(r, "x-amz-sdk-checksum-algorithm"); sdk != "" {
		if used == "" {
			return invalidRequest("x-amz-sdk-checksum-algorithm specified, but no corresponding x-amz-checksum-* or x-amz-trailer headers were found.")
		}
		if !strings.EqualFold(sdk, used) {
			return invalidRequest("Value for x-amz-sdk-checksum-algorithm header is invalid.")
		}
	}
	return nil
}

func readCapped(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, errObjectTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, errObjectTooLarge
	}
	return body, nil
}
