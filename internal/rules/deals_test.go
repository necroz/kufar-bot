package rules

import (
	"fmt"
	"testing"

	"kufar-bot/internal/kufar"
)

func TestDealsCompareOtherSellersOnly(t *testing.T) {
	var ads []kufar.Ad
	for i, p := range []int64{8000, 9000, 9500, 10000, 10500, 999999} {
		ads = append(ads, kufar.Ad{AccountID: fmt.Sprint(i), Category: "net", Condition: "used", Subject: "Keenetic KN-1010", PriceKopecks: p})
	}
	ads[0].Subject = "Продам KEENETIC KN 1010!"
	for i := 0; i < 30; i++ {
		ads = append(ads, ads[5])
	}
	markDeals(ads)
	if ads[0].DealMedian != 10000 || ads[0].DealSellers != 5 || ads[1].DealMedian != 0 {
		t.Fatal(ads[:2])
	}
	for _, change := range []func(*kufar.Ad){
		func(a *kufar.Ad) { a.Subject = "Keenetic KN-1810" },
		func(a *kufar.Ad) { a.Condition = "new" },
		func(a *kufar.Ad) { a.Category = "phone" },
		func(a *kufar.Ad) { a.PriceKopecks = 0 },
		func(a *kufar.Ad) { a.AccountID = "0" },
		func(a *kufar.Ad) { a.AccountID = "" },
	} {
		sample := append([]kufar.Ad(nil), ads...)
		sample[0].DealMedian = 0
		change(&sample[1])
		markDeals(sample)
		if sample[0].DealMedian != 0 {
			t.Fatal("insufficient comparable offers")
		}
	}
}
