package op

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 仪表盘（管理员）的按时间段拆分统计。
//
// 做法照 model_rank.go：数据来自请求日志，库里的行 + 还没落库的内存队列合在一起、按 id
// 去重；模型名、费用、成功/失败的口径与模型排行一致。区别只有一个——这里**必须带时间段**：
//
//   - 起止都是统计时区（stats_timezone）里的日期，最多 StatsRangeMaxDays 天，结束日不能晚于今天；
//   - 查询只走 `time >= ? AND time < ?`，在 SQLite 上用 INDEXED BY 钉死现有的
//     idx_relay_logs_time，不让规划器为了省一次排序改走 user_id / channel 之类的索引
//     去扫全表（生产库 18GB）；
//   - 聚合在 SQL 里做（GROUP BY），每个分组只回一行，内存占用与日志条数无关。
//
// 日志被删除（保留天数 / 容量上限 / 手动清空）之前，用量已经折叠进 stats_usage_rollups，
// 两边合起来算；返回里带 oldest_log_time，页面据此提示。只有超出统计保留期
// （stats_keep_period）的日子才真的缺数据。被标成 stats_counted=false 的行（模型测试、
// 本地校验拦下的空请求）不计入，和主页的全站统计一致。

// statsOldestLogTime 是库里日志、折叠用量与内存队列里最早的时间；MIN(time) 由时间索引直接给出。
func statsOldestLogTime(ctx context.Context) (int64, error) {
	conn := db.GetReadDB().WithContext(ctx)
	var oldest sql.NullInt64
	if err := conn.Raw("SELECT MIN(time) FROM relay_logs").Scan(&oldest).Error; err != nil {
		return 0, err
	}
	result := int64(0)
	if oldest.Valid {
		result = oldest.Int64
	}
	if statsRollupReady(conn) {
		var rolled sql.NullInt64
		if err := conn.Raw("SELECT MIN(bucket_hour) FROM stats_usage_rollups").Scan(&rolled).Error; err != nil {
			return 0, err
		}
		if rolled.Valid {
			result = statsEarliest(result, rolled.Int64)
		}
	}
	relayLogCacheLock.Lock()
	for _, l := range relayLogCache.rows {
		if l.Time > 0 && (result == 0 || l.Time < result) {
			result = l.Time
		}
	}
	relayLogCacheLock.Unlock()
	return result, nil
}

func statsSortItems(items []model.StatsBreakdownItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].TotalCost != items[j].TotalCost {
			return items[i].TotalCost > items[j].TotalCost
		}
		if items[i].Requests() != items[j].Requests() {
			return items[i].Requests() > items[j].Requests()
		}
		return items[i].Key < items[j].Key
	})
}

// StatsBreakdownGet 按 by 拆开一段时间的用量。limit <= 0 用默认值；by=hour 不截断。
func StatsBreakdownGet(ctx context.Context, rng StatsRange, by string, limit int) (model.StatsBreakdown, error) {
	spec, err := statsAggSpecFor(by, rng)
	if err != nil {
		return model.StatsBreakdown{}, err
	}
	groups, err := statsAggregate(ctx, by, spec, rng)
	if err != nil {
		return model.StatsBreakdown{}, err
	}
	oldest, err := statsOldestLogTime(ctx)
	if err != nil {
		return model.StatsBreakdown{}, err
	}

	result := model.StatsBreakdown{From: rng.FromDate, To: rng.ToDate, By: by, Days: rng.Days, Start: rng.Start, End: rng.End, OldestLogTime: oldest}
	for _, g := range groups {
		result.Total.Add(g.usage)
	}

	if by == StatsByHour {
		bounds := rng.hourBounds()
		items := make([]model.StatsBreakdownItem, len(bounds)-1)
		for i := range items {
			items[i] = model.StatsBreakdownItem{
				Key:   strconv.Itoa(i),
				Name:  time.Unix(bounds[i], 0).In(rng.loc).Format("15:04"),
				Start: bounds[i],
			}
		}
		for _, g := range groups {
			if i, err := strconv.Atoi(g.k1); err == nil && i >= 0 && i < len(items) {
				items[i].StatsUsage.Add(g.usage)
			}
		}
		result.Items = items
		result.ItemCount = len(items)
		return result, nil
	}

	items := make([]model.StatsBreakdownItem, 0, len(groups))
	for _, g := range groups {
		item := model.StatsBreakdownItem{Key: g.k1, Name: g.name, StatsUsage: g.usage}
		if by == StatsByModel {
			item.Name = g.k1
		} else {
			item.ID, _ = strconv.Atoi(g.k1)
		}
		if by == StatsByAPIKey {
			item.UserID = g.owner
		}
		items = append(items, item)
	}
	statsSortItems(items)
	result.ItemCount = len(items)
	if by == StatsByUser {
		active := 0
		for _, item := range items {
			if item.ID > 0 {
				active++
			}
		}
		result.ActiveUsers = &active
	}

	if limit <= 0 {
		limit = statsBreakdownDefaultLimit
	}
	if limit > statsBreakdownMaxLimit {
		limit = statsBreakdownMaxLimit
	}
	if len(items) > limit {
		others := model.StatsUsage{}
		for _, item := range items[limit:] {
			others.Add(item.StatsUsage)
		}
		result.Others = &others
		result.OthersCount = len(items) - limit
		items = items[:limit]
	}
	if err := statsResolveNames(ctx, by, items); err != nil {
		return model.StatsBreakdown{}, err
	}
	result.Items = items
	return result, nil
}

// StatsUserTrendGet 返回这段时间花费最多的前 top 个用户，以及他们每天的用量。
// 一次扫描按（用户, 天）分组，再在内存里挑前几名。
func StatsUserTrendGet(ctx context.Context, rng StatsRange, top int) (model.StatsUserTrend, error) {
	if top <= 0 {
		top = statsUserTrendDefaultTop
	}
	if top > statsUserTrendMaxTop {
		top = statsUserTrendMaxTop
	}
	groups, err := statsAggregate(ctx, "user-trend", statsUserDaySpec(rng), rng)
	if err != nil {
		return model.StatsUserTrend{}, err
	}
	oldest, err := statsOldestLogTime(ctx)
	if err != nil {
		return model.StatsUserTrend{}, err
	}

	dates := rng.dates()
	byUser := make(map[int]*model.StatsUserTrendUser)
	for _, g := range groups {
		id, err := strconv.Atoi(g.k1)
		if err != nil || id <= 0 {
			// user_id=0 不是一个人（没归属的 Key / 管理令牌），不进「前几名」。
			continue
		}
		day, err := strconv.Atoi(g.k2)
		if err != nil || day < 0 || day >= len(dates) {
			continue
		}
		u := byUser[id]
		if u == nil {
			u = &model.StatsUserTrendUser{UserID: id, Name: g.name, Points: make([]model.StatsUsage, len(dates))}
			byUser[id] = u
		}
		if u.Name == "" {
			u.Name = g.name
		}
		u.Points[day].Add(g.usage)
		u.Total.Add(g.usage)
	}

	users := make([]model.StatsUserTrendUser, 0, len(byUser))
	for _, u := range byUser {
		users = append(users, *u)
	}
	sort.SliceStable(users, func(i, j int) bool {
		if users[i].Total.TotalCost != users[j].Total.TotalCost {
			return users[i].Total.TotalCost > users[j].Total.TotalCost
		}
		if users[i].Total.Requests() != users[j].Total.Requests() {
			return users[i].Total.Requests() > users[j].Total.Requests()
		}
		return users[i].UserID < users[j].UserID
	})
	if len(users) > top {
		users = users[:top]
	}

	items := make([]model.StatsBreakdownItem, len(users))
	for i, u := range users {
		items[i] = model.StatsBreakdownItem{ID: u.UserID, Name: u.Name}
	}
	if err := statsResolveNames(ctx, StatsByUser, items); err != nil {
		return model.StatsUserTrend{}, err
	}
	for i := range users {
		users[i].Name = items[i].Name
		users[i].Missing = items[i].Missing
	}
	return model.StatsUserTrend{From: rng.FromDate, To: rng.ToDate, Dates: dates, Users: users, OldestLogTime: oldest}, nil
}

// statsResolveNames 用当前的名字（用户名 / Key 名 / 渠道名 / 方案名）替换日志里记的旧名字；
// 已经删掉的标 Missing，名字留日志里的。只查本页这几行的 id。
func statsResolveNames(ctx context.Context, by string, items []model.StatsBreakdownItem) error {
	ids := make([]int, 0, len(items))
	for _, item := range items {
		if item.ID > 0 {
			ids = append(ids, item.ID)
		}
	}
	conn := db.GetReadDB().WithContext(ctx)
	names := make(map[int]string, len(ids))
	owners := make(map[int]int)
	switch by {
	case StatsByUser:
		if len(ids) > 0 {
			var users []model.User
			if err := conn.Select("id", "username").Where("id IN ?", ids).Find(&users).Error; err != nil {
				return err
			}
			for _, u := range users {
				names[u.ID] = u.Username
			}
		}
	case StatsByAPIKey:
		if len(ids) > 0 {
			var keys []model.APIKey
			if err := conn.Select("id", "name", "user_id").Where("id IN ?", ids).Find(&keys).Error; err != nil {
				return err
			}
			for _, k := range keys {
				names[k.ID] = k.Name
				owners[k.ID] = k.UserID
			}
		}
	case StatsByChannel:
		if len(ids) > 0 {
			var channels []model.Channel
			if err := conn.Select("id", "name").Where("id IN ?", ids).Find(&channels).Error; err != nil {
				return err
			}
			for _, ch := range channels {
				names[ch.ID] = ch.Name
			}
		}
	case StatsByPlan:
		if len(ids) > 0 {
			var plans []model.AccessPlan
			if err := conn.Select("id", "slug", "display_name").Where("id IN ?", ids).Find(&plans).Error; err != nil {
				return err
			}
			for _, p := range plans {
				name := strings.TrimSpace(p.DisplayName)
				if name == "" {
					name = p.Slug
				}
				names[p.ID] = name
			}
		}
	default:
		return nil
	}

	for i := range items {
		if items[i].ID <= 0 {
			continue
		}
		name, ok := names[items[i].ID]
		if !ok {
			items[i].Missing = true
			continue
		}
		items[i].Name = name
		if owner, ok := owners[items[i].ID]; ok {
			items[i].UserID = owner
		}
	}

	if by == StatsByAPIKey {
		ownerIDs := make([]int, 0, len(items))
		for _, item := range items {
			if item.UserID > 0 {
				ownerIDs = append(ownerIDs, item.UserID)
			}
		}
		if len(ownerIDs) > 0 {
			var users []model.User
			if err := conn.Select("id", "username").Where("id IN ?", ownerIDs).Find(&users).Error; err != nil {
				return err
			}
			userNames := make(map[int]string, len(users))
			for _, u := range users {
				userNames[u.ID] = u.Username
			}
			for i := range items {
				items[i].UserName = userNames[items[i].UserID]
			}
		}
	}
	return nil
}
