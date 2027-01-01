// Notices: oturum listesindeki hangi değişikliğin bildirileceğini seçer.
// Yalnızca Foundation kullanır; notices_test.go bunu gerçek listeyle dener.

import Foundation

// SessionList, kokpitin GET /api/sessions yanıtıdır.
struct SessionList: Decodable {
    var sessions: [Session]?
}

struct Session: Decodable {
    var id: String
    var title: String?
    var status: String
    var workspace: String
    var live: Bool?
    var waiting: Bool?

    enum CodingKeys: String, CodingKey {
        case id, title, status, workspace, live
        case waiting = "waiting_approval"
    }

    var project: String { (workspace as NSString).lastPathComponent }
}

struct Notice: Equatable {
    var session: String
    var title: String
    var body: String
}

// notices, iki liste arasında onay beklemeye başlayan ve biten oturumlardır.
// Öncekinde olmayan oturum yalnızca onay bekliyorsa bildirilir: başka
// süreçlerin eski oturumları da listede görünür.
func notices(from old: [Session], to new: [Session]) -> [Notice] {
    let before = Dictionary(old.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
    return new.compactMap { s in
        let was = before[s.id]
        let what: String
        if s.live == true {
            guard s.waiting == true, was?.waiting != true else { return nil }
            what = "Onayını bekliyor"
        } else {
            guard was?.live == true else { return nil }
            what = s.status == "completed" ? "Bitti" : "Yarıda kaldı"
        }
        let title = s.title ?? ""
        return Notice(session: s.id, title: what, body: title.isEmpty ? s.project : title + "\n" + s.project)
    }
}
