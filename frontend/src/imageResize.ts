// The one photo resize: the longer side is scaled down to at most max pixels
// and the result is a JPEG data URL at quality 0.8. List photos and receipt
// photos both go through it, so a 5 to 10 MB phone photo is sent at a few
// hundred KB.

export const PHOTO_MAX_PX = 1024

// Receipts keep more pixels: a long receipt's small print must stay readable.
// 1568 px is the longest side the reading model uses without scaling down.
export const RECEIPT_MAX_PX = 1568

export function fitWithin(width: number, height: number, max = PHOTO_MAX_PX): { w: number; h: number } {
  if (width <= max && height <= max) return { w: width, h: height }
  if (width > height) return { w: max, h: Math.round(height * max / width) }
  return { w: Math.round(width * max / height), h: max }
}

export function resizeImageFile(file: Blob, max = PHOTO_MAX_PX): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error('read'))
    reader.onload = () => {
      const img = new Image()
      img.onerror = () => reject(new Error('load'))
      img.onload = () => {
        try {
          const { w, h } = fitWithin(img.width, img.height, max)
          const canvas = document.createElement('canvas')
          canvas.width = w
          canvas.height = h
          const ctx = canvas.getContext('2d')
          if (!ctx) { reject(new Error('canvas')); return }
          ctx.drawImage(img, 0, 0, w, h)
          resolve(canvas.toDataURL('image/jpeg', 0.8))
        } catch (err) {
          reject(err)
        }
      }
      img.src = reader.result as string
    }
    reader.readAsDataURL(file)
  })
}
