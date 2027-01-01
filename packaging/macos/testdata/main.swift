// Girdi: art arda alınmış oturum listeleri, her satırda bir JSON.
// Çıktı: her bildirim için "oturum|başlık|metin" satırı.
import Foundation

var last: [Session] = []
while let line = readLine() {
    let list = try JSONDecoder().decode(SessionList.self, from: Data(line.utf8)).sessions ?? []
    for n in notices(from: last, to: list) {
        print([n.session, n.title, n.body.replacingOccurrences(of: "\n", with: " / ")].joined(separator: "|"))
    }
    last = list
}
