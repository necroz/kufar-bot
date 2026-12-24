package telegram

import "sync"

// keyedLockEntry — мьютекс одного пользователя и число ожидающих его горутин.
type keyedLockEntry struct {
	mu   sync.Mutex
	refs int
}

// keyedLock сериализует обработку обновлений одного пользователя, не мешая
// другим пользователям, и удаляет записи после освобождения.
type keyedLock struct {
	mu      sync.Mutex
	entries map[int64]*keyedLockEntry
}

func newKeyedLock() *keyedLock {
	return &keyedLock{entries: make(map[int64]*keyedLockEntry)}
}

// Lock захватывает мьютекс ключа и возвращает функцию разблокировки.
func (k *keyedLock) Lock(id int64) func() {
	if k == nil {
		return func() {}
	}
	k.mu.Lock()
	if k.entries == nil {
		k.entries = make(map[int64]*keyedLockEntry)
	}
	entry := k.entries[id]
	if entry == nil {
		entry = &keyedLockEntry{}
		k.entries[id] = entry
	}
	entry.refs++
	k.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		k.mu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(k.entries, id)
		}
		k.mu.Unlock()
	}
}
