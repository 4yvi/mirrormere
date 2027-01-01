// Gives the video its original brightness back. Chrome on a Mac shows video with a gamma of 1.961, like QuickTime,
// so midtones in the captured tab are about 7 levels lighter than in the video itself.

const VERTEX = `#version 300 es
out vec2 place;
void main() { // one triangle over the whole frame
  place = vec2(gl_VertexID << 1 & 2, gl_VertexID & 2);
  gl_Position = vec4(place * 2.0 - 1.0, 0, 1);
}`;
const FRAGMENT = `#version 300 es
precision highp float;
uniform sampler2D source;
in vec2 place;
out vec4 color;
void main() {
  vec3 c = texture(source, vec2(place.x, 1.0 - place.y)).rgb;
  vec3 light = mix(c / 12.92, pow((c + 0.055) / 1.055, vec3(2.4)), step(0.04045, c));
  color = vec4(pow(light, vec3(1.0 / 1.961)), 1);
}`;

export class Tone {
  constructor(width, height) {
    this.canvas = new OffscreenCanvas(width, height);
    const gl = this.canvas.getContext('webgl2', { alpha: false, antialias: false, depth: false });
    if (!gl) return;
    const program = gl.createProgram();
    for (const [type, text] of [[gl.VERTEX_SHADER, VERTEX], [gl.FRAGMENT_SHADER, FRAGMENT]]) {
      const shader = gl.createShader(type);
      gl.shaderSource(shader, text);
      gl.compileShader(shader);
      gl.attachShader(program, shader);
    }
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) return;
    gl.useProgram(program);
    gl.bindTexture(gl.TEXTURE_2D, gl.createTexture());
    for (const name of [gl.TEXTURE_MIN_FILTER, gl.TEXTURE_MAG_FILTER]) gl.texParameteri(gl.TEXTURE_2D, name, gl.NEAREST);
    for (const name of [gl.TEXTURE_WRAP_S, gl.TEXTURE_WRAP_T]) gl.texParameteri(gl.TEXTURE_2D, name, gl.CLAMP_TO_EDGE);
    this.gl = gl;
  }

  // A canvas with the corrected picture. Valid until the next call. If the GPU
  // is not available, returns the canvas as it is: lighter, but the show goes on.
  apply(canvas) {
    const { gl } = this;
    if (!gl || gl.isContextLost()) return canvas;
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, canvas);
    gl.drawArrays(gl.TRIANGLES, 0, 3);
    return this.canvas;
  }
}
