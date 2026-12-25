package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
)

// maxHubPageSize is the largest page the hub serves (services/hub/internal/api/pagination.go).
const maxHubPageSize = 200

// hubPageSet is a paginated hub list read across pages: the items collected, the
// hub's total of matching items, and the first page's envelope for its other fields.
type hubPageSet struct {
	Items     []map[string]any
	Total     int
	FirstPage map[string]any
}

// readHubPages collects up to want items from a paginated hub list, following
// page=1.. until it has them or the hub has no more. It never sends the hub's
// limit parameter: the hub applies limit before it pages and clamps it, so a
// limit would cut the set instead of sizing the read.
func readHubPages(ctx context.Context, client *http.Client, baseURL, path string, query url.Values, keyName string, want int) (hubPageSet, error) {
	result := hubPageSet{Items: []map[string]any{}}
	if want <= 0 {
		return result, nil
	}
	result.Items = make([]map[string]any, 0, want)
	pageSize := want
	if pageSize > maxHubPageSize {
		pageSize = maxHubPageSize
	}

	for page := 1; ; page++ {
		q := make(url.Values, len(query)+2)
		for key, values := range query {
			q[key] = append([]string(nil), values...)
		}
		q.Set("page", strconv.Itoa(page))
		q.Set("pageSize", strconv.Itoa(pageSize))
		body, err := hubGet(ctx, client, baseURL, path+"?"+q.Encode())
		if err != nil {
			return result, err
		}
		pageItems, err := decodeWrapped(body, keyName)
		if err != nil {
			return result, err
		}

		var envelope map[string]any
		_ = json.Unmarshal(body, &envelope)
		total := len(pageItems)
		totalPages := 1
		if envelope != nil {
			if value, ok := envelope["total"].(float64); ok {
				total = int(value)
			}
			if value, ok := envelope["totalPages"].(float64); ok {
				totalPages = int(value)
			}
			if totalPages == 0 && total > 0 {
				totalPages = (total + pageSize - 1) / pageSize
			}
		}
		if page == 1 {
			result.Total = total
			result.FirstPage = envelope
		}

		pageEmpty := len(pageItems) == 0
		remaining := want - len(result.Items)
		if remaining < len(pageItems) {
			pageItems = pageItems[:remaining]
		}
		result.Items = append(result.Items, pageItems...)
		if len(result.Items) >= want || page >= totalPages || pageEmpty {
			break
		}
	}
	return result, nil
}
