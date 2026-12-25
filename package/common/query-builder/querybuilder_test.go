package querybuilder_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"go.mongodb.org/mongo-driver/v2/bson"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	querybuilder "github.com/gestgo/gest/package/common/query-builder"
	qgorm "github.com/gestgo/gest/package/common/query-builder/gorm"
	qmongo "github.com/gestgo/gest/package/common/query-builder/mongo"
)

type address struct {
	City   string `json:"city" bson:"city_name" filterable:"true"`
	Secret string `json:"secret"`
}
type user struct {
	ID       uint       `json:"id"`
	Name     string     `json:"name" bson:"full_name,omitempty" gorm:"column:full_name" filterable:"true"`
	Age      int        `json:"age" filterable:"true"`
	Joined   *time.Time `json:"joined" bson:"joined" filterable:"true"`
	Password string     `json:"password"`
	Homes    []address  `json:"homes" bson:"homes" gorm:"-" filterable:"true"`
}

func TestMongo(t *testing.T) {
	when := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]bson.M{
		``:             {},
		`{"rules":[]}`: {},
		`{"field":"age","operator":">=","value":18}`:                                                                        {"age": bson.M{"$gte": 18}},
		`{"field":"name","operator":"contains","value":"a.*"}`:                                                              {"full_name": bson.Regex{Pattern: `a\.\*`, Options: "i"}},
		`{"field":"homes.city","operator":"in","value":["HN"]}`:                                                             {"homes.city_name": bson.M{"$in": []string{"HN"}}},
		`{"condition":"or","rules":[{"field":"joined","operator":"<","value":"2026-01-02T00:00:00Z"},{"condition":"and"}]}`: {"$or": bson.A{bson.M{"joined": bson.M{"$lt": when}}}},
	} {
		if got, err := qmongo.Parse[user]([]byte(in)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s\n got %v (%v)\nwant %v", in, got, err, want)
		}
	}
}

func TestRejected(t *testing.T) {
	deep := strings.Repeat(`{"rules":[`, 10) + strings.Repeat(`]}`, 10)
	wide := `{"rules":[` + strings.TrimSuffix(strings.Repeat(`{"field":"age","operator":"=","value":1},`, 101), ",") + `]}`
	for _, in := range []string{
		`{`, deep, wide,
		`{"field":"password","operator":"=","value":"x"}`,
		`{"field":"homes.secret","operator":"=","value":"x"}`,
		`{"field":"homes","operator":"=","value":{}}`,
		`{"field":"nope","operator":"=","value":"x"}`,
		`{"field":"age","operator":"$where","value":1}`,
		`{"field":"age","value":1}`,
		`{"field":"age","operator":"=","value":{"$gt":0}}`,
		`{"field":"age","operator":"="}`,
		`{"field":"age","operator":"in","value":[]}`,
		`{"field":"age","operator":"contains","value":"1"}`,
		`{"condition":"xor","rules":[]}`,
	} {
		if n, err := querybuilder.Parse[user]([]byte(in)); !errors.Is(err, querybuilder.ErrInvalid) {
			t.Errorf("%.60s = %v, %v", in, n, err)
		}
	}
}

func TestGorm(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/t.db"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}
	if err := errors.Join(db.AutoMigrate(&user{}), db.Create([]*user{{Name: "An", Age: 20}, {Name: "100%", Age: 30}, {Name: "Binh", Age: 40}}).Error); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		`{"field":"name","operator":"contains","value":"%"}`:    "100%",
		`{"field":"name","operator":"contains","value":"AN"}`:   "An",
		`{"field":"age","operator":"not in","value":[20,30]}`:   "Binh",
		`{"field":"age","operator":"!=","value":20}`:            "100%,Binh",
		`{"field":"name","operator":"=","value":"' OR 1=1 --"}`: "",
		`{"rules":[{"condition":"or","rules":[{"field":"age","operator":"=","value":20},{"field":"age","operator":"=","value":40}]},{"field":"age","operator":">","value":25}]}`: "Binh",
	} {
		where, err := qgorm.Parse[user]([]byte(in), db.NamingStrategy)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		var names []string
		// The extra condition checks that an OR cannot escape its parentheses.
		if err := db.Model(&user{}).Where("age > ?", 0).Where(where).Order("id").Pluck("full_name", &names).Error; err != nil || strings.Join(names, ",") != want {
			t.Errorf("%s = %v %v", in, names, err)
		}
	}
	if _, err := qgorm.Parse[user]([]byte(`{"field":"homes.city","operator":"=","value":"x"}`), db.NamingStrategy); !errors.Is(err, querybuilder.ErrInvalid) {
		t.Errorf("err = %v", err)
	}
}
