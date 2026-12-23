package kufar

import (
	"context"
	"net/url"
)

// Categories получает дерево категорий Kufar и кэширует его на всё время
// жизни клиента. Параллельные вызовы не приводят к повторным HTTP-запросам.
func (c *Client) Categories(ctx context.Context) ([]Category, error) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.categoriesLoaded {
		return append([]Category(nil), c.categories...), nil
	}

	endpoint := c.baseURL + "/category-tree/v1/category_tree"
	q := url.Values{}
	q.Set("lang", "ru")
	var payload categoryTreeResponse
	if err := c.doJSON(ctx, endpoint, q, &payload); err != nil {
		return nil, err
	}

	out := make([]Category, 0, len(payload.Categories))
	for _, item := range payload.Categories {
		out = append(out, flattenCategory(item, "")...)
	}
	c.categories = out
	c.categoriesLoaded = true
	return append([]Category(nil), out...), nil
}

type categoryTreeResponse struct {
	Categories []apiCategory `json:"categories"`
}

type apiCategory struct {
	ID            jsonString    `json:"id"`
	Name          string        `json:"name"`
	NameRU        string        `json:"name_ru"`
	Subcategories []apiCategory `json:"subcategories"`
}

// flattenCategory переводит вложенное дерево в плоский список в порядке
// обхода: родитель, затем его подкатегории.
func flattenCategory(item apiCategory, parentName string) []Category {
	name := item.NameRU
	if name == "" {
		name = item.Name
	}
	cat := Category{
		ID:         string(item.ID),
		Name:       name,
		ParentName: parentName,
	}
	out := []Category{cat}
	for _, sub := range item.Subcategories {
		out = append(out, flattenCategory(sub, name)...)
	}
	return out
}
