package lake

import (
	"encoding/json/v2"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	topicName  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)
	dbSelector = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}\.[a-z][a-z0-9_]{0,62}\.[a-z][a-z0-9_]{0,62}$`)
)

// Only accept specific, credential-free options for the selected producer.
// Never include a private selector or option value in a diagnostic.
func validateSource(producer, selector, start, format string, options map[string]string) error {
	switch producer {
	case "objects":
		if selector == "" || len(selector) > 1024 || strings.ContainsAny(selector, "\x00\r\n*?") || strings.Contains("/"+selector+"/", "/../") ||
			(start != "existingAndFuture" && start != "futureOnly") {
			return errors.New("Use an exact object prefix and start existingAndFuture or futureOnly.")
		}
		switch format {
		case "jsonLines", "parquet":
			if len(options) > 0 {
				return errors.New("Only CSV object sources accept options.")
			}
		case "csv":
			for k, v := range options {
				switch k {
				case "delimiter":
					if utf8.RuneCountInString(v) != 1 || strings.ContainsAny(v, "\r\n\x00\"") {
						return errors.New("Choose one CSV delimiter character.")
					}
				case "header":
					if v != "true" && v != "false" {
						return errors.New("Use true or false for the CSV header option.")
					}
				case "null":
					if len(v) > 128 {
						return errors.New("Choose a CSV null marker of at most 128 bytes.")
					}
				default:
					return errors.New("CSV options are delimiter, header and null.")
				}
			}
		default:
			return errors.New("Use jsonLines, csv or parquet for objects.")
		}
	case "databases":
		if !dbSelector.MatchString(selector) || format != "" || (start != "snapshot" && start != "snapshotAndChanges") {
			return errors.New("Use database.schema.table with snapshot or snapshotAndChanges and omit format.")
		}
		if !namePattern.MatchString(options["user"]) || (start == "snapshotAndChanges" && options["key"] == "") {
			return errors.New("Specify the managed read-only user and the ordered primary key for changes.")
		}
		for k, v := range options {
			if k == "user" {
				continue
			}
			if k != "key" {
				return errors.New("Database options are user and key.")
			}
			seen := map[string]bool{}
			for _, key := range strings.Split(v, ",") {
				if !namePattern.MatchString(key) || seen[key] {
					return errors.New("Provide distinct, comma-separated primary key columns.")
				}
				seen[key] = true
			}
		}
	case "hostedqueues":
		return validateKafka(selector, start, format, options)
	default:
		return errors.New("Select a supported producer.")
	}
	return nil
}

func validateKafka(selector, start, format string, o map[string]string) error {
	if !topicName.MatchString(selector) || selector == "." || selector == ".." || (format != "json" && format != "text" && format != "keyedJson") {
		return errors.New("Use an exact Kafka topic and json, text or keyedJson format.")
	}
	switch start {
	case "earliestRetained", "latest":
	case "timestamp":
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", o["timestamp"]); err != nil {
			return errors.New("Specify a UTC timestamp with milliseconds.")
		}
	case "offsets":
		var offsets map[string]string
		if json.Unmarshal([]byte(o["offsets"]), &offsets) != nil || len(offsets) == 0 {
			return errors.New("Supply a JSON map of partitions to decimal-string offsets.")
		}
		for p, v := range offsets {
			if !counter.MatchString(p) || !counter.MatchString(v) {
				return errors.New("Specify nonnegative partition numbers and offsets.")
			}
		}
	default:
		return errors.New("Start at earliestRetained, latest, timestamp or offsets.")
	}
	for k, v := range o {
		switch k {
		case "newPartitions":
			if v != "earliestRetained" && v != "block" {
				return errors.New("Set newPartitions to earliestRetained or block.")
			}
		case "tombstones":
			if v != "block" && (v != "delete" || format != "keyedJson" || o["keyField"] == "") {
				return errors.New("Use block, or delete with keyedJson and keyField.")
			}
		case "offsets", "timestamp":
			if k != start {
				return errors.New("Only supply an option for the selected Kafka start.")
			}
		default:
			if (k != "keyField" && k != "valueField" && k != "timestampField" && !(strings.HasPrefix(k, "header.") && len(k) > 7 && len(k) <= 128)) || !namePattern.MatchString(v) {
				return errors.New("Use supported Kafka mapping options and lowercase field names.")
			}
		}
	}
	return nil
}
