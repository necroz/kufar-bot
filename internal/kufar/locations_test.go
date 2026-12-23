package kufar

import "testing"

func TestLocationsGomel(t *testing.T) {
	region, ok := RegionByID(2)
	if !ok || region.Name != "Гомельская область" {
		t.Fatalf("RegionByID(2) = %+v, %v", region, ok)
	}
	area, ok := AreaByID(2, 5)
	if !ok || area.Name != "Гомель" {
		t.Fatalf("AreaByID(2,5) = %+v, %v", area, ok)
	}
	area, ok = AreaByID(2, 6)
	if !ok || area.Name != "Жлобин" {
		t.Fatalf("AreaByID(2,6) = %+v, %v", area, ok)
	}
}

func TestLocationsCatalogComplete(t *testing.T) {
	if len(Regions) != 7 {
		t.Fatalf("регионов = %d, ожидалось 7", len(Regions))
	}
	for _, r := range Regions {
		if len(AreasByRegion[r.ID]) == 0 {
			t.Errorf("у региона %d нет районов", r.ID)
		}
		if _, ok := RegionByID(r.ID); !ok {
			t.Errorf("RegionByID(%d) не найден", r.ID)
		}
	}
	if r, ok := RegionByID(7); !ok || r.Name != "Минск" {
		t.Errorf("RegionByID(7) = %+v, %v", r, ok)
	}
	if a, ok := AreaByID(7, 29); !ok || a.Name != "Московский" {
		t.Errorf("AreaByID(7,29) = %+v, %v", a, ok)
	}
	if a, ok := AreaByID(1, 1); !ok || a.Name != "Брест" {
		t.Errorf("AreaByID(1,1) = %+v, %v", a, ok)
	}
	if _, ok := RegionByID(999); ok {
		t.Error("RegionByID(999) должен вернуть false")
	}
	if _, ok := AreaByID(2, 999); ok {
		t.Error("AreaByID(2,999) должен вернуть false")
	}
	if _, ok := AreaByID(1, 5); ok {
		t.Error("AreaByID(1,5) не должен находить район Гомеля в Брестской области")
	}
}
