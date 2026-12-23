#ifndef FZ_UI_TEXT_H
#define FZ_UI_TEXT_H
#include <stddef.h>
#include <stdint.h>

// Every function returning char * returns NULL on success or a message the caller frees.
// Text is UTF-8 with its length in bytes; it is only read during the call.

char *fz_ui_text_font_new(double size, double weight, int mono, int italic, int digits, void **font,
		       double *ascent, double *descent);
void fz_ui_text_font_free(void *font);
char *fz_ui_text_width(void *font, const char *s, size_t n, double *width);
// Draws s in white at x = 0 on a w x h gray bitmap at scale, its baseline that many device pixels
// above the bottom edge.
char *fz_ui_text_draw(void *font, const char *s, size_t n, uint8_t *gray, size_t w, size_t h, double scale,
		   double baseline);

// An image copied from premultiplied BGRA rows, top down, in sRGB.
char *fz_ui_image_new(const uint8_t *bgra, size_t w, size_t h, void **image);
void fz_ui_image_free(void *image);
// Draws the image into the caller's premultiplied BGRA rows.
char *fz_ui_image_read(void *image, uint8_t *bgra, size_t w, size_t h);

#endif
