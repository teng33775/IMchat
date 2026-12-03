let database;

function openOutbox() {
  if (database) return database;
  database = new Promise((resolve, reject) => {
    const request = indexedDB.open('imchat-outbox', 1);
    request.onupgradeneeded = () => {
      const drafts = request.result.createObjectStore('drafts', {keyPath: 'id'});
      drafts.createIndex('owner', 'owner');
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  }).catch(error => { database = undefined; throw error; });
  return database;
}

async function withDrafts(mode, operation) {
  const db = await openOutbox();
  return new Promise((resolve, reject) => {
    const transaction = db.transaction('drafts', mode);
    const request = operation(transaction.objectStore('drafts'));
    transaction.oncomplete = () => resolve(request.result);
    transaction.onabort = () => reject(transaction.error || request.error);
  });
}

export function saveDraft(draft) {
  return withDrafts('readwrite', store => store.put(draft));
}

export function removeDraft(id) {
  return withDrafts('readwrite', store => store.delete(id));
}

export async function draftsForUser(owner) {
  const drafts = await withDrafts('readonly', store => store.index('owner').getAll(owner));
  return drafts.sort((a, b) => a.createdAt - b.createdAt);
}
