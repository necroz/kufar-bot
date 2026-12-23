package kufar

// Region — область или город республиканского значения Kufar.
type Region struct {
	ID   int
	Name string
}

// Area — город или район внутри региона Kufar.
type Area struct {
	ID   int
	Name string
}

// Regions — справочник регионов Kufar (источник ID: Kufar API,
// сверено с TechUnRestricted/Kufar-Telegram-Notifier/include/kufar.hpp).
var Regions = []Region{
	{ID: 1, Name: "Брестская область"},
	{ID: 2, Name: "Гомельская область"},
	{ID: 3, Name: "Гродненская область"},
	{ID: 4, Name: "Могилёвская область"},
	{ID: 5, Name: "Минская область"},
	{ID: 6, Name: "Витебская область"},
	{ID: 7, Name: "Минск"},
}

// AreasByRegion — справочник городов и районов по ID региона.
var AreasByRegion = map[int][]Area{
	1: {
		{ID: 1, Name: "Брест"},
		{ID: 37, Name: "Барановичи"},
		{ID: 38, Name: "Берёза"},
		{ID: 123, Name: "Белоозёрск"},
		{ID: 48, Name: "Ганцевичи"},
		{ID: 49, Name: "Дрогичин"},
		{ID: 50, Name: "Жабинка"},
		{ID: 51, Name: "Иваново"},
		{ID: 52, Name: "Ивацевичи"},
		{ID: 53, Name: "Каменец"},
		{ID: 2, Name: "Кобрин"},
		{ID: 3, Name: "Лунинец"},
		{ID: 54, Name: "Ляховичи"},
		{ID: 55, Name: "Малорита"},
		{ID: 4, Name: "Пинск"},
		{ID: 56, Name: "Пружаны"},
		{ID: 57, Name: "Столин"},
		{ID: 31, Name: "Другие"},
	},
	2: {
		{ID: 5, Name: "Гомель"},
		{ID: 128, Name: "Брагин"},
		{ID: 58, Name: "Буда-Кошелёво"},
		{ID: 59, Name: "Ветка"},
		{ID: 60, Name: "Добруш"},
		{ID: 61, Name: "Ельск"},
		{ID: 62, Name: "Житковичи"},
		{ID: 6, Name: "Жлобин"},
		{ID: 63, Name: "Калинковичи"},
		{ID: 129, Name: "Корма"},
		{ID: 130, Name: "Лельчицы"},
		{ID: 131, Name: "Лоев"},
		{ID: 7, Name: "Мозырь"},
		{ID: 132, Name: "Октябрьский"},
		{ID: 64, Name: "Наровля"},
		{ID: 65, Name: "Петриков"},
		{ID: 8, Name: "Речица"},
		{ID: 66, Name: "Рогачёв"},
		{ID: 39, Name: "Светлогорск"},
		{ID: 67, Name: "Хойники"},
		{ID: 68, Name: "Чечерск"},
		{ID: 32, Name: "Другие"},
	},
	3: {
		{ID: 9, Name: "Гродно"},
		{ID: 69, Name: "Берёзовка"},
		{ID: 133, Name: "Берестовица"},
		{ID: 40, Name: "Волковыск"},
		{ID: 134, Name: "Вороново"},
		{ID: 70, Name: "Дятлово"},
		{ID: 135, Name: "Зельва"},
		{ID: 71, Name: "Ивье"},
		{ID: 136, Name: "Кореличи"},
		{ID: 10, Name: "Лида"},
		{ID: 72, Name: "Мосты"},
		{ID: 73, Name: "Новогрудок"},
		{ID: 74, Name: "Островец"},
		{ID: 75, Name: "Ошмяны"},
		{ID: 76, Name: "Свислочь"},
		{ID: 77, Name: "Скидель"},
		{ID: 11, Name: "Слоним"},
		{ID: 41, Name: "Сморгонь"},
		{ID: 78, Name: "Щучин"},
		{ID: 33, Name: "Другие"},
	},
	4: {
		{ID: 13, Name: "Могилёв"},
		{ID: 137, Name: "Белыничи"},
		{ID: 12, Name: "Бобруйск"},
		{ID: 79, Name: "Быхов"},
		{ID: 80, Name: "Глуск"},
		{ID: 42, Name: "Горки"},
		{ID: 138, Name: "Дрибин"},
		{ID: 81, Name: "Кировск"},
		{ID: 82, Name: "Климовичи"},
		{ID: 83, Name: "Кличев"},
		{ID: 139, Name: "Краснополье"},
		{ID: 140, Name: "Круглое"},
		{ID: 84, Name: "Костюковичи"},
		{ID: 43, Name: "Кричев"},
		{ID: 85, Name: "Мстиславль"},
		{ID: 14, Name: "Осиповичи"},
		{ID: 86, Name: "Славгород"},
		{ID: 87, Name: "Чаусы"},
		{ID: 88, Name: "Чериков"},
		{ID: 89, Name: "Шклов"},
		{ID: 141, Name: "Хотимск"},
		{ID: 34, Name: "Другие"},
	},
	5: {
		{ID: 142, Name: "Минская область"},
		{ID: 91, Name: "Березино"},
		{ID: 15, Name: "Борисов"},
		{ID: 92, Name: "Вилейка"},
		{ID: 93, Name: "Воложин"},
		{ID: 94, Name: "Дзержинск"},
		{ID: 44, Name: "Жодино"},
		{ID: 143, Name: "Заславль"},
		{ID: 95, Name: "Клецк"},
		{ID: 96, Name: "Копыль"},
		{ID: 97, Name: "Крупки"},
		{ID: 98, Name: "Логойск"},
		{ID: 99, Name: "Любань"},
		{ID: 122, Name: "Марьина Горка"},
		{ID: 16, Name: "Молодечно"},
		{ID: 100, Name: "Мядель"},
		{ID: 101, Name: "Несвиж"},
		{ID: 145, Name: "Руденск"},
		{ID: 17, Name: "Слуцк"},
		{ID: 102, Name: "Смолевичи"},
		{ID: 45, Name: "Солигорск"},
		{ID: 103, Name: "Старые Дороги"},
		{ID: 104, Name: "Столбцы"},
		{ID: 105, Name: "Узда"},
		{ID: 144, Name: "Фаниполь"},
		{ID: 106, Name: "Червень"},
		{ID: 35, Name: "Другие"},
	},
	6: {
		{ID: 18, Name: "Витебск"},
		{ID: 125, Name: "Бешенковичи"},
		{ID: 107, Name: "Барань"},
		{ID: 108, Name: "Браслав"},
		{ID: 109, Name: "Верхнедвинск"},
		{ID: 110, Name: "Глубокое"},
		{ID: 111, Name: "Городок"},
		{ID: 112, Name: "Докшицы"},
		{ID: 113, Name: "Дубровно"},
		{ID: 114, Name: "Лепель"},
		{ID: 115, Name: "Лиозно"},
		{ID: 116, Name: "Миоры"},
		{ID: 117, Name: "Новолукомль"},
		{ID: 46, Name: "Новополоцк"},
		{ID: 19, Name: "Орша"},
		{ID: 20, Name: "Полоцк"},
		{ID: 47, Name: "Поставы"},
		{ID: 118, Name: "Россоны"},
		{ID: 119, Name: "Сенно"},
		{ID: 120, Name: "Толочин"},
		{ID: 126, Name: "Ушачи"},
		{ID: 121, Name: "Чашники"},
		{ID: 127, Name: "Шарковщина"},
		{ID: 124, Name: "Шумилино"},
		{ID: 36, Name: "Другие"},
	},
	7: {
		{ID: 22, Name: "Центральный"},
		{ID: 23, Name: "Советский"},
		{ID: 24, Name: "Первомайский"},
		{ID: 25, Name: "Партизанский"},
		{ID: 26, Name: "Заводской"},
		{ID: 27, Name: "Ленинский"},
		{ID: 28, Name: "Октябрьский"},
		{ID: 29, Name: "Московский"},
		{ID: 30, Name: "Фрунзенский"},
	},
}

// RegionByID возвращает регион по ID.
func RegionByID(id int) (Region, bool) {
	for _, r := range Regions {
		if r.ID == id {
			return r, true
		}
	}
	return Region{}, false
}

// AreaByID возвращает район/город по ID региона и ID района.
func AreaByID(regionID, areaID int) (Area, bool) {
	for _, a := range AreasByRegion[regionID] {
		if a.ID == areaID {
			return a, true
		}
	}
	return Area{}, false
}
